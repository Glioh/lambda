# Review only. A different account, backend and explicit AMI selection are mandatory.
variable "staging_account_id" {
  type = string
  validation {
    condition     = can(regex("^[0-9]{12}$", var.staging_account_id)) && var.staging_account_id != var.account_id
    error_message = "Choose a separate production account."
  }
}
variable "ami_id" {
  type = string
  validation {
    condition     = can(regex("^ami-[a-f0-9]{17}$", var.ami_id))
    error_message = "Choose an approved ECS-optimized amd64 AMI."
  }
}

locals {
  name = "lambda-production"
  app  = [for s in module.network.topology.subnets : s.id if s.tier == "app"]
  db   = [for s in module.network.topology.subnets : s.id if s.tier == "db"]
}

module "network" {
  source         = "../../modules/network"
  private_layers = true
  name           = local.name
  cidr           = "10.43.0.0/16"
  zones          = ["us-east-2a", "us-east-2b"]
}

resource "aws_default_security_group" "closed" {
  vpc_id  = module.network.topology.vpc_id
  ingress = []
  egress  = []
}

resource "aws_security_group" "tier" {
  for_each = toset(["api", "worker", "migrate", "db", "web", "host", "endpoint", "alb"])
  name     = "${local.name}-${each.key}"
  vpc_id   = module.network.topology.vpc_id
}

locals {
  hops = merge({
    web = { from = "web", to = "alb", port = 4000 }
    alb = { from = "alb", to = "api", port = 4000 }
    }, { for role in ["api", "worker", "migrate"] : role => { from = role, to = "db", port = 5432 } },
  { for role in ["api", "worker", "migrate", "web", "host"] : "${role}-endpoint" => { from = role, to = "endpoint", port = 443 } })
}
resource "aws_vpc_security_group_ingress_rule" "hop" {
  for_each                     = local.hops
  security_group_id            = aws_security_group.tier[each.value.to].id
  referenced_security_group_id = aws_security_group.tier[each.value.from].id
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}
resource "aws_vpc_security_group_egress_rule" "hop" {
  for_each                     = local.hops
  security_group_id            = aws_security_group.tier[each.value.from].id
  referenced_security_group_id = aws_security_group.tier[each.value.to].id
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}

resource "aws_vpc_endpoint" "private" {
  for_each            = toset(["ecs", "ecs-agent", "ecs-telemetry", "logs", "ecr.api", "ecr.dkr", "secretsmanager"])
  vpc_id              = module.network.topology.vpc_id
  service_name        = "com.amazonaws.us-east-2.${each.key}"
  vpc_endpoint_type   = "Interface"
  private_dns_enabled = true
  subnet_ids          = local.app
  security_group_ids  = [aws_security_group.tier["endpoint"].id]
}

resource "aws_ecs_cluster" "app" {
  name = local.name
  setting {
    name  = "containerInsights"
    value = "enabled"
  }
}
module "compute" {
  source          = "../../modules/compute"
  name            = local.name
  cluster         = aws_ecs_cluster.app.name
  subnets         = local.app
  security_groups = [aws_security_group.tier["host"].id]
  production      = true
  ami_id          = var.ami_id
  depends_on      = [aws_vpc_endpoint.private]
}

resource "aws_db_subnet_group" "db" {
  name       = local.name
  subnet_ids = local.db
}
resource "aws_db_instance" "db" {
  identifier                  = local.name
  engine                      = "postgres"
  engine_version              = "17.12"
  db_name                     = "lambda"
  username                    = "lambda_admin"
  manage_master_user_password = true
  instance_class              = "db.m6g.large"
  allocated_storage           = 100
  storage_type                = "gp3"
  storage_encrypted           = true
  multi_az                    = true
  backup_retention_period     = 14
  deletion_protection         = true
  skip_final_snapshot         = false
  final_snapshot_identifier   = "${local.name}-final"
  copy_tags_to_snapshot       = true
  db_subnet_group_name        = aws_db_subnet_group.db.name
  vpc_security_group_ids      = [aws_security_group.tier["db"].id]
  publicly_accessible         = false
  lifecycle {
    prevent_destroy = true
  }
}
