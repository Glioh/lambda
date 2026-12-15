variable "serve" {
  type        = bool
  default     = false
  description = "Enable only after the one-shot migration succeeds."
}

resource "aws_ecs_service" "app" {
  for_each        = var.serve ? toset(["api", "web"]) : toset([])
  name            = "${local.name}-${each.key}"
  cluster         = "lambda-staging"
  task_definition = aws_ecs_task_definition.task[each.key].arn
  desired_count   = 1
  capacity_provider_strategy {
    capacity_provider = each.key == "api" ? module.compute.provider_name : "FARGATE"
    weight            = 1
  }
  deployment_circuit_breaker {
    enable   = true
    rollback = true
  }
  network_configuration {
    subnets          = [for subnet in aws_subnet.app : subnet.id]
    security_groups  = concat([aws_security_group.trial["client"].id, aws_security_group.trial[each.key].id], each.key == "api" ? [data.aws_security_group.tier["api"].id] : [])
    assign_public_ip = false
  }
  dynamic "load_balancer" {
    for_each = each.key == "api" ? [1] : []
    content {
      target_group_arn = aws_lb_target_group.api.arn
      container_name   = "api"
      container_port   = 4000
    }
  }
  health_check_grace_period_seconds = each.key == "api" ? 60 : null
  depends_on                        = [aws_lb_listener.api, aws_iam_role_policy.database, aws_iam_role_policy.provider, aws_vpc_security_group_egress_rule.proxy, aws_vpc_endpoint.private, aws_vpc_endpoint.layers]
  lifecycle {
    ignore_changes = [desired_count, task_definition]
  }
}

output "handoff" {
  value = {
    services = { for name, svc in aws_ecs_service.app : name => svc.name }
    provider = module.compute.provider_name
    group    = module.compute.group_name
    tasks    = { for name, task in aws_ecs_task_definition.task : name => task.arn }
  }
}
