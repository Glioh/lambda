terraform {
  required_providers {
    aws = { source = "hashicorp/aws" }
  }
}

variable "account_id" { type = string }
variable "vpc_id" { type = string }
variable "zone" { type = string }
variable "relay_group_id" { type = string }

# Separate routing keeps the ECR layer gateway out of the persistent app subnets.
resource "aws_subnet" "preview" {
  vpc_id                  = var.vpc_id
  availability_zone       = var.zone
  cidr_block              = "10.42.32.0/24"
  map_public_ip_on_launch = false
  tags                    = { Name = "lambda-staging-web-preview" }
}

resource "aws_route_table" "preview" {
  vpc_id = var.vpc_id
}

resource "aws_route_table_association" "preview" {
  subnet_id      = aws_subnet.preview.id
  route_table_id = aws_route_table.preview.id
}

resource "aws_security_group" "web" {
  name   = "lambda-staging-web-preview"
  vpc_id = var.vpc_id
}

resource "aws_security_group" "endpoints" {
  name   = "lambda-staging-web-endpoints"
  vpc_id = var.vpc_id
}

locals {
  flows = {
    relay = { source = var.relay_group_id, target = aws_security_group.web.id, port = 3000 }
    pull  = { source = aws_security_group.web.id, target = aws_security_group.endpoints.id, port = 443 }
  }
}

resource "aws_vpc_security_group_ingress_rule" "private" {
  for_each                     = local.flows
  security_group_id            = each.value.target
  referenced_security_group_id = each.value.source
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}

resource "aws_vpc_security_group_egress_rule" "private" {
  for_each                     = local.flows
  security_group_id            = each.value.source
  referenced_security_group_id = each.value.target
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}

resource "aws_vpc_endpoint" "service" {
  for_each            = toset(["ecr.api", "ecr.dkr", "logs"])
  service_name        = "com.amazonaws.us-east-2.${each.key}"
  vpc_id              = var.vpc_id
  vpc_endpoint_type   = "Interface"
  private_dns_enabled = true
  subnet_ids          = [aws_subnet.preview.id]
  security_group_ids  = [aws_security_group.endpoints.id]
}

resource "aws_vpc_endpoint" "layers" {
  vpc_id          = var.vpc_id
  service_name    = "com.amazonaws.us-east-2.s3"
  route_table_ids = [aws_route_table.preview.id]
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = "*"
      Action    = "s3:GetObject"
      Resource  = "arn:aws:s3:::prod-us-east-2-starport-layer-bucket/*"
    }]
  })
}

resource "aws_vpc_security_group_egress_rule" "layers" {
  security_group_id = aws_security_group.web.id
  prefix_list_id    = aws_vpc_endpoint.layers.prefix_list_id
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_ecs_task_definition" "web" {
  family                   = "lambda-staging-private-preview"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = "256"
  memory                   = "512"
  execution_role_arn       = "arn:aws:iam::${var.account_id}:role/lambda-staging-web-execution"
  container_definitions = jsonencode([{
    name         = "web"
    image        = "${var.account_id}.dkr.ecr.us-east-2.amazonaws.com/lambda-staging/web@sha256:4ab1998dbfd0d3e025d254626752cc5aeda00cdf1b03ff96341cac6687354cc4"
    essential    = true
    portMappings = [{ containerPort = 3000 }]
    command = ["sh", "-ec", <<-SH
      export WORKOS_COOKIE_PASSWORD=$(node -p 'crypto.randomBytes(32).toString("hex")')
      exec node apps/web/server.js
    SH
    ]
    environment = [
      { name = "WORKOS_CLIENT_ID", value = "client_local" },
      { name = "WORKOS_API_KEY", value = "sk_test_local" },
      { name = "NEXT_PUBLIC_WORKOS_REDIRECT_URI", value = "http://localhost:13000/callback" },
      { name = "API_URL", value = "http://127.0.0.1:4000" }
    ]
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        awslogs-region        = "us-east-2"
        awslogs-group         = "/lambda/staging/web"
        awslogs-stream-prefix = "preview"
      }
    }
  }])
}

resource "aws_ecs_service" "web" {
  depends_on = [aws_vpc_endpoint.service, aws_route_table_association.preview, aws_vpc_security_group_egress_rule.layers, aws_vpc_security_group_ingress_rule.private, aws_vpc_security_group_egress_rule.private]

  name            = "lambda-private-preview"
  cluster         = "arn:aws:ecs:us-east-2:${var.account_id}:cluster/lambda-staging"
  task_definition = aws_ecs_task_definition.web.arn
  desired_count   = 1
  launch_type     = "FARGATE"
  network_configuration {
    assign_public_ip = false
    security_groups  = [aws_security_group.web.id]
    subnets          = [aws_subnet.preview.id]
  }
  deployment_circuit_breaker {
    enable   = true
    rollback = false
  }
}
