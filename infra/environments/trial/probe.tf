# Use the scanned Node image without the web application's configuration or secrets.
resource "aws_ecs_task_definition" "probe" {
  family                   = "${local.name}-probe"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = "256"
  memory                   = "512"
  execution_role_arn       = aws_ecs_task_definition.task["web"].execution_role_arn
  container_definitions = jsonencode([{
    name             = "probe"
    image            = jsondecode(aws_ecs_task_definition.task["web"].container_definitions)[0].image
    environment      = [{ name = "API_URL", value = local.environment.web.API_URL }]
    command          = ["node", "--input-type=module", "-e", file("${path.module}/probe.mjs")]
    logConfiguration = jsondecode(aws_ecs_task_definition.task["web"].container_definitions)[0].logConfiguration
    essential        = true
  }])
}

output "probe" {
  value = {
    cluster = "lambda-staging"
    task    = aws_ecs_task_definition.probe.arn
    network = { awsvpcConfiguration = {
      subnets        = [for subnet in aws_subnet.app : subnet.id]
      securityGroups = [aws_security_group.trial["client"].id, aws_security_group.trial["web"].id]
      assignPublicIp = "DISABLED"
    } }
  }
}
