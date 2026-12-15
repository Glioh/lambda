locals {
  zones = ["us-east-2a", "us-east-2b"]
}

resource "aws_subnet" "app" {
  for_each                = toset(local.zones)
  availability_zone       = each.key
  cidr_block              = cidrsubnet("10.42.0.0/16", 8, 40 + index(local.zones, each.key))
  map_public_ip_on_launch = false
  vpc_id                  = data.aws_vpc.staging.id
}

resource "aws_route_table" "app" {
  vpc_id = data.aws_vpc.staging.id
}

resource "aws_route_table_association" "app" {
  for_each       = aws_subnet.app
  subnet_id      = each.value.id
  route_table_id = aws_route_table.app.id
}

resource "aws_security_group" "trial" {
  for_each = toset(["client", "endpoint", "alb", "api", "web"])
  name     = "${local.name}-${each.key}"
  vpc_id   = data.aws_vpc.staging.id
}

data "aws_security_group" "tier" {
  for_each = toset(["api", "worker", "migrate"])
  name     = "lambda-staging-${each.key}"
  vpc_id   = data.aws_vpc.staging.id
}

locals {
  internal = {
    endpoints = { source = "client", destination = "endpoint", port = 443 }
    web       = { source = "web", destination = "alb", port = 4000 }
    backend   = { source = "alb", destination = "api", port = 4000 }
  }
}

resource "aws_vpc_security_group_ingress_rule" "private" {
  for_each                     = local.internal
  security_group_id            = aws_security_group.trial[each.value.destination].id
  referenced_security_group_id = aws_security_group.trial[each.value.source].id
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}

resource "aws_vpc_security_group_egress_rule" "private" {
  for_each                     = local.internal
  security_group_id            = aws_security_group.trial[each.value.source].id
  referenced_security_group_id = aws_security_group.trial[each.value.destination].id
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}

resource "aws_vpc_endpoint" "private" {
  for_each            = toset(["ecs", "ecs-agent", "ecs-telemetry", "ecr.api", "ecr.dkr", "secretsmanager", "logs"])
  vpc_id              = data.aws_vpc.staging.id
  service_name        = "com.amazonaws.us-east-2.${each.key}"
  vpc_endpoint_type   = "Interface"
  private_dns_enabled = true
  subnet_ids          = [aws_subnet.app["us-east-2a"].id]
  security_group_ids  = [aws_security_group.trial["endpoint"].id]
}

resource "aws_vpc_endpoint" "layers" {
  vpc_id          = data.aws_vpc.staging.id
  service_name    = "com.amazonaws.us-east-2.s3"
  route_table_ids = [aws_route_table.app.id]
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
  security_group_id = aws_security_group.trial["client"].id
  prefix_list_id    = aws_vpc_endpoint.layers.prefix_list_id
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

module "compute" {
  source          = "../../modules/compute"
  name            = local.name
  cluster         = "lambda-staging"
  subnets         = [for subnet in aws_subnet.app : subnet.id]
  security_groups = [aws_security_group.trial["client"].id]
  production      = false
  ami_id          = "ami-06dc58749d5542cf2"
}

resource "aws_lb" "api" {
  name            = local.name
  internal        = true
  subnets         = [for subnet in aws_subnet.app : subnet.id]
  security_groups = [aws_security_group.trial["alb"].id]
  idle_timeout    = 150
}

resource "aws_lb_target_group" "api" {
  name                 = local.name
  vpc_id               = data.aws_vpc.staging.id
  port                 = 4000
  protocol             = "HTTP"
  target_type          = "ip"
  deregistration_delay = 120
  health_check {
    path              = "/api/health"
    interval          = 15
    healthy_threshold = 2
  }
}

resource "aws_lb_listener" "api" {
  load_balancer_arn = aws_lb.api.arn
  port              = 4000
  protocol          = "HTTP"
  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.api.arn
  }
}
