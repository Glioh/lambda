# Empty until all immutable images and separately populated runtime secrets exist.
variable "digests" {
  type    = map(string)
  default = {}
  validation {
    condition     = length(var.digests) == 0 || (toset(keys(var.digests)) == toset(["api", "worker", "web", "migrate"]) && alltrue([for d in var.digests : can(regex("^sha256:[0-9a-f]{64}$", d))]))
    error_message = "Supply all four immutable digests together."
  }
}

variable "activate" {
  type        = bool
  default     = false
  description = "Requires approved private egress, scoped database roles, secrets, migration and private ingress."
  validation {
    condition     = !var.activate || length(var.digests) == 4
    error_message = "Seed and verify images before starting services."
  }
}

locals {
  common  = ["LAMBDA_OWNER_ID", "WORKOS_API_KEY", "WORKOS_CLIENT_ID"]
  backend = concat(local.common, ["PGPASSWORD", "R2_ACCOUNT_ID", "R2_ACCESS_KEY_ID", "R2_SECRET_ACCESS_KEY", "R2_BUCKET_NAME", "R2_ALLOWED_ORIGINS", "TEMPORAL_ADDRESS", "TEMPORAL_NAMESPACE", "TEMPORAL_API_KEY", "SECRETS_KEK_RING", "SECRETS_ACTIVE_KEK"])
  fields = {
    web    = concat(local.common, ["WORKOS_COOKIE_PASSWORD", "NEXT_PUBLIC_WORKOS_REDIRECT_URI"])
    api    = local.backend
    worker = local.backend
  }
  login   = { api = "lambda_api", worker = "lambda_worker", migrate = "lambda_admin" }
  secrets = merge({ for k, v in aws_secretsmanager_secret.runtime : k => v.arn }, { migrate = aws_db_instance.db.master_user_secret[0].secret_arn })
  ports   = { web = 3000, api = 4000 }
  caps    = { web = 6, api = 6, worker = 3 }
}

# Secret contents are intentionally owned outside Terraform.
resource "aws_secretsmanager_secret" "runtime" {
  for_each                = local.fields
  name                    = "/lambda/production/${each.key}"
  recovery_window_in_days = 30
}

resource "aws_iam_role" "task" {
  for_each           = aws_ecr_repository.images
  name               = "${local.name}-${each.key}-task"
  assume_role_policy = local.execution_trust
}

resource "aws_iam_role_policy" "runtime" {
  for_each = aws_iam_role.execution
  role     = each.value.name
  name     = "runtime-secret"
  policy = jsonencode({
    Version   = "2012-10-17"
    Statement = [{ Effect = "Allow", Action = "secretsmanager:GetSecretValue", Resource = local.secrets[each.key] }]
  })
}

resource "aws_ecs_task_definition" "app" {
  for_each                 = var.digests
  family                   = "${local.name}-${each.key}"
  network_mode             = "awsvpc"
  requires_compatibilities = [each.key == "api" ? "EC2" : "FARGATE"]
  execution_role_arn       = aws_iam_role.execution[each.key].arn
  task_role_arn            = aws_iam_role.task[each.key].arn
  cpu                      = "512"
  memory                   = "1024"
  container_definitions = jsonencode([merge({
    name         = each.key
    image        = "${aws_ecr_repository.images[each.key].repository_url}@${each.value}"
    essential    = true
    stopTimeout  = 60
    portMappings = contains(keys(local.ports), each.key) ? [{ containerPort = local.ports[each.key] }] : []
    environment = each.key == "web" ? [{ name = "API_URL", value = "http://${aws_lb.api.dns_name}:4000" }] : [
      { name = "DATABASE_URL", value = "postgresql://${local.login[each.key]}@${aws_db_instance.db.endpoint}/lambda?sslmode=verify-full&sslrootcert=/etc/ssl/rds-us-east-2.pem" },
      { name = "AGENT_DISABLED", value = "true" },
      { name = "LAMBDA_METRICS_ENV", value = "production" }
    ]
    secrets = each.key == "migrate" ? [{ name = "PGPASSWORD", valueFrom = "${local.secrets.migrate}:password::" }] : [for field in local.fields[each.key] : { name = field, valueFrom = "${local.secrets[each.key]}:${field}::" }]
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        awslogs-group         = aws_cloudwatch_log_group.service[each.key].name
        awslogs-region        = "us-east-2"
        awslogs-stream-prefix = "ecs"
      }
    }
    }, each.key == "api" ? {
    healthCheck = { command = ["CMD-SHELL", "wget -q -O /dev/null http://127.0.0.1:4000/api/health || exit 1"], interval = 15, timeout = 5, retries = 3, startPeriod = 30 }
  } : {})])
}

resource "aws_ecs_service" "app" {
  for_each        = var.activate ? local.caps : {}
  name            = "${local.name}-${each.key}"
  cluster         = aws_ecs_cluster.app.name
  task_definition = aws_ecs_task_definition.app[each.key].arn
  desired_count   = 2
  capacity_provider_strategy {
    capacity_provider = each.key == "api" ? module.compute.provider_name : "FARGATE"
    weight            = 1
  }
  deployment_circuit_breaker {
    enable   = true
    rollback = true
  }
  network_configuration {
    subnets          = local.app
    security_groups  = [aws_security_group.tier[each.key].id]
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
  depends_on                        = [aws_lb_listener.api, aws_iam_role_policy.runtime, aws_iam_role_policy.execution, aws_vpc_endpoint.layers]
  lifecycle {
    ignore_changes = [desired_count, task_definition]
  }
}

module "scaling" {
  source              = "../../modules/scaling"
  cluster             = aws_ecs_cluster.app.name
  services            = { for k, s in aws_ecs_service.app : k => { name = s.name, minimum = 2, maximum = local.caps[k] } }
  api_label           = "${aws_lb.api.arn_suffix}/${aws_lb_target_group.api.arn_suffix}"
  requests_per_minute = 120
}

output "handoff" {
  value = {
    cluster      = aws_ecs_cluster.app.name
    provider     = module.compute.provider_name
    group        = module.compute.group_name
    services     = { for k, s in aws_ecs_service.app : k => s.name }
    tasks        = { for k, t in aws_ecs_task_definition.app : k => t.arn }
    roles        = { for k, r in aws_iam_role.task : k => r.arn }
    repositories = { for k, r in aws_ecr_repository.images : k => r.repository_url }
    migration    = { subnets = local.app, security_groups = [aws_security_group.tier["migrate"].id], assign_public_ip = false }
  }
}
