resource "aws_lb" "api" {
  name            = local.name
  internal        = true
  subnets         = local.app
  security_groups = [aws_security_group.tier["alb"].id]
  idle_timeout    = 150
}

resource "aws_lb_target_group" "api" {
  name                 = local.name
  vpc_id               = module.network.topology.vpc_id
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
