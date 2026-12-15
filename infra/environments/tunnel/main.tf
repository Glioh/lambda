terraform {
  required_version = "~> 1.17.0"
  backend "s3" {
    key          = "staging/tunnel.tfstate"
    region       = "us-east-2"
    encrypt      = true
    use_lockfile = true
  }
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }
}

variable "account_id" {
  type     = string
  nullable = false
  validation {
    condition     = can(regex("^[0-9]{12}$", var.account_id))
    error_message = "Expected a 12-digit staging account ID."
  }
}

provider "aws" {
  region              = "us-east-2"
  allowed_account_ids = [var.account_id]
  default_tags {
    tags = {
      Project     = "lambda"
      Environment = "staging"
      ManagedBy   = "terraform"
      Purpose     = "tunnel-probe"
    }
  }
}

data "aws_subnet" "private" {
  filter {
    name   = "tag:Name"
    values = ["lambda-staging-app-us-east-2a"]
  }
  filter {
    name   = "map-public-ip-on-launch"
    values = ["false"]
  }
}

data "aws_ami" "linux" {
  most_recent = true
  owners      = ["amazon"]
  filter {
    name   = "name"
    values = ["al2023-ami-2023.*-kernel-6.*-x86_64"]
  }
  filter {
    name   = "state"
    values = ["available"]
  }
}

resource "aws_security_group" "probe" {
  name        = "lambda-staging-probe"
  description = "No incoming traffic"
  vpc_id      = data.aws_subnet.private.vpc_id
}

resource "aws_security_group" "endpoint" {
  name        = "lambda-staging-ssm"
  description = "HTTPS from the isolated probe only"
  vpc_id      = data.aws_subnet.private.vpc_id
}

resource "aws_vpc_security_group_egress_rule" "agent" {
  security_group_id            = aws_security_group.probe.id
  referenced_security_group_id = aws_security_group.endpoint.id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

resource "aws_vpc_security_group_ingress_rule" "endpoint" {
  security_group_id            = aws_security_group.endpoint.id
  referenced_security_group_id = aws_security_group.probe.id
  ip_protocol                  = "tcp"
  from_port                    = 443
  to_port                      = 443
}

resource "aws_vpc_endpoint" "agent" {
  for_each            = toset(["ssm", "ssmmessages"])
  service_name        = "com.amazonaws.us-east-2.${each.key}"
  vpc_endpoint_type   = "Interface"
  vpc_id              = data.aws_subnet.private.vpc_id
  subnet_ids          = [data.aws_subnet.private.id]
  security_group_ids  = [aws_security_group.endpoint.id]
  private_dns_enabled = true
}

resource "aws_iam_role" "agent" {
  name = "lambda-staging-tunnel-probe"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy" "agent" {
  name = "register-and-open-session-channels"
  role = aws_iam_role.agent.name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Action = [
        "ssm:UpdateInstanceInformation",
        "ssmmessages:CreateControlChannel", "ssmmessages:OpenControlChannel",
        "ssmmessages:CreateDataChannel", "ssmmessages:OpenDataChannel"
      ]
      Resource  = "*"
      Condition = { StringEquals = { "aws:RequestedRegion" = "us-east-2" } }
    }]
  })
}

resource "aws_iam_instance_profile" "agent" {
  name = aws_iam_role.agent.name
  role = aws_iam_role.agent.name
}

resource "aws_instance" "probe" {
  depends_on = [aws_vpc_endpoint.agent, aws_iam_role_policy.agent, aws_vpc_security_group_egress_rule.agent, aws_vpc_security_group_ingress_rule.endpoint]

  ami                                  = data.aws_ami.linux.id
  instance_type                        = "t3.micro"
  subnet_id                            = data.aws_subnet.private.id
  associate_public_ip_address          = false
  vpc_security_group_ids               = [aws_security_group.probe.id]
  iam_instance_profile                 = aws_iam_instance_profile.agent.name
  instance_initiated_shutdown_behavior = "terminate"
  user_data_replace_on_change          = true
  tags                                 = { Name = "lambda-staging-tunnel-probe" }

  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }
  credit_specification {
    cpu_credits = "standard"
  }
  root_block_device {
    encrypted             = true
    delete_on_termination = true
    volume_type           = "gp3"
    volume_size           = 8
  }

  # No application or user data. The shutdown timer only covers EC2 and its disk.
  user_data = <<-SH
    #!/bin/bash
    set -eu
    shutdown -h +30
    systemctl enable --now amazon-ssm-agent
    install -d -m 755 /srv/probe
    echo lambda-private-probe >/srv/probe/index.html
    exec runuser -u nobody -- python3 -m http.server 3000 --bind 127.0.0.1 --directory /srv/probe
  SH
}

output "target" {
  value = aws_instance.probe.id
}
