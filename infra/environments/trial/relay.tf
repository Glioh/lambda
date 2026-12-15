variable "temporary_r2_account" {
  type        = string
  default     = null
  description = "Opt in to the temporary outbound relay with the nonsecret R2 account identifier."
  validation {
    condition     = var.temporary_r2_account == null || can(regex("^[a-f0-9]{32}$", var.temporary_r2_account))
    error_message = "Expected a lowercase R2 account identifier."
  }
}
locals {
  relay_enabled = var.temporary_r2_account != null
  relay_count   = local.relay_enabled ? 1 : 0
  relay_ip      = "10.42.42.10"
}
resource "aws_internet_gateway" "relay" {
  count  = local.relay_count
  vpc_id = data.aws_vpc.staging.id
}
resource "aws_subnet" "relay" {
  count                   = local.relay_count
  vpc_id                  = data.aws_vpc.staging.id
  availability_zone       = local.zones[0]
  cidr_block              = "10.42.42.0/28"
  map_public_ip_on_launch = false
}
resource "aws_route_table" "relay" {
  count  = local.relay_count
  vpc_id = data.aws_vpc.staging.id
  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.relay[0].id
  }
}
resource "aws_route_table_association" "relay" {
  count          = local.relay_count
  route_table_id = aws_route_table.relay[0].id
  subnet_id      = aws_subnet.relay[0].id
}
resource "aws_security_group" "relay" {
  count  = local.relay_count
  name   = "${local.name}-relay"
  vpc_id = data.aws_vpc.staging.id
}
resource "aws_vpc_security_group_ingress_rule" "relay" {
  for_each                     = local.relay_enabled ? toset(["api", "web"]) : toset([])
  security_group_id            = aws_security_group.relay[0].id
  referenced_security_group_id = aws_security_group.trial[each.key].id
  ip_protocol                  = "tcp"
  from_port                    = 3128
  to_port                      = 3128
}
resource "aws_vpc_security_group_egress_rule" "relay" {
  count             = local.relay_count
  security_group_id = aws_security_group.relay[0].id
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}
resource "aws_instance" "relay" {
  count                                = local.relay_count
  ami                                  = "ami-0e46f1bab509edbe1"
  instance_type                        = "t3.micro"
  subnet_id                            = aws_subnet.relay[0].id
  private_ip                           = local.relay_ip
  associate_public_ip_address          = true
  vpc_security_group_ids               = [aws_security_group.relay[0].id]
  instance_initiated_shutdown_behavior = "terminate"
  user_data_replace_on_change          = true
  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }
  root_block_device {
    encrypted             = true
    delete_on_termination = true
  }
  credit_specification { cpu_credits = "standard" }
  tags = { Name = "${local.name}-relay" }
  lifecycle {
    precondition {
      condition     = var.proxy_ipv4 == null || var.proxy_ipv4 == local.relay_ip
      error_message = "Only connect to the managed relay when enabled."
    }
  }
  depends_on = [aws_route_table_association.relay, aws_vpc_security_group_egress_rule.relay, aws_vpc_security_group_ingress_rule.relay]
  user_data  = <<-BOOT
    #!/bin/bash
    set -eu
    shutdown -h +60
    echo '${filebase64("${path.module}/relay.py")}' | base64 -d > /opt/relay.py
    chmod 0444 /opt/relay.py
    systemd-run --unit=staging-relay -p DynamicUser=yes -p NoNewPrivileges=yes -p ProtectSystem=strict -p PrivateTmp=yes -p StandardOutput=journal+console -p StandardError=journal+console -p TasksMax=128 -p MemoryMax=192M -p RuntimeMaxSec=3300 /usr/bin/python3 /opt/relay.py ${var.temporary_r2_account}
  BOOT
}
