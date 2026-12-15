variable "image_tag" {
  type    = string
  default = "46a12335346bf77483ac363ae6bfaf963a1e8fcd"
  validation {
    condition     = can(regex("^[a-f0-9]{40}$", var.image_tag))
    error_message = "Choose an immutable release commit."
  }
}

locals {
  workloads = toset(["api", "worker", "web", "migrate"])
  db_secret = aws_db_instance.trial.master_user_secret[0].secret_arn
  db_env = {
    DATABASE_URL       = "postgresql://lambda_admin@${aws_db_instance.trial.endpoint}/lambda?sslmode=verify-full&sslrootcert=/etc/ssl/rds-us-east-2.pem"
    DATABASE_MAX_CONNS = "6"
  }
  # This disconnected probe must never accept real identities.
  identity = local.connected ? local.proxy : {
    WORKOS_CLIENT_ID = "client_local"
    WORKOS_API_KEY   = "sk_test_local"
    LAMBDA_OWNER_ID  = "user_disabled"
  }
  environment = {
    api     = merge(local.db_env, local.identity, { DATABASE_URL = replace(local.db_env.DATABASE_URL, "lambda_admin@", "lambda_trial_api@"), LAMBDA_PRIVATE_STAGING = "1", AGENT_DISABLED = "true", R2_ALLOWED_ORIGINS = "http://localhost:3000", LAMBDA_METRICS_ENV = "staging" })
    worker  = merge(local.db_env, local.identity, { LAMBDA_METRICS_ENV = "staging" })
    migrate = local.db_env
    web = merge(local.identity, {
      LAMBDA_PRIVATE_STAGING          = "1"
      NEXT_PUBLIC_WORKOS_REDIRECT_URI = "http://localhost:3000/callback"
      API_URL                         = "http://${aws_lb.api.dns_name}:4000"
    })
  }
  ports = { api = 4000, web = 3000 }
}

data "aws_ecr_image" "release" {
  for_each        = local.workloads
  repository_name = "lambda-staging/${each.key}"
  image_tag       = var.image_tag
}

resource "aws_iam_role_policy" "database" {
  for_each = toset(["api", "migrate"])
  name     = local.name
  role     = "lambda-staging-${each.key}-execution"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "secretsmanager:GetSecretValue"
      Resource = each.key == "api" ? [aws_secretsmanager_secret.api.arn] : [aws_secretsmanager_secret.api.arn, local.db_secret]
    }]
  })
}

resource "aws_ecs_task_definition" "task" {
  for_each                 = local.workloads
  depends_on               = [aws_secretsmanager_secret_version.api]
  family                   = "${local.name}-${each.key}"
  requires_compatibilities = [each.key == "api" ? "EC2" : "FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = "256"
  memory                   = "512"
  execution_role_arn       = "arn:aws:iam::${var.account_id}:role/lambda-staging-${each.key}-execution"
  container_definitions = jsonencode([merge({
    name        = each.key
    image       = "${var.account_id}.dkr.ecr.us-east-2.amazonaws.com/lambda-staging/${each.key}@${data.aws_ecr_image.release[each.key].image_digest}"
    essential   = true
    stopTimeout = 60
    environment = [for key, value in local.environment[each.key] : { name = key, value = value }]
    secrets = concat(local.injected[each.key], contains(local.consumers, each.key) ? [
      for field in local.fields[each.key] : { name = field, valueFrom = "${data.aws_secretsmanager_secret.provider[each.key].arn}:${field}::" }
    ] : [])
    portMappings = contains(keys(local.ports), each.key) ? [{ containerPort = local.ports[each.key] }] : []
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        awslogs-group         = "/lambda/staging/${each.key}"
        awslogs-region        = "us-east-2"
        awslogs-stream-prefix = "trial"
      }
    }
    }, each.key == "web" && !local.connected ? {
    command = ["sh", "-ec", "export WORKOS_COOKIE_PASSWORD=$(node -p 'crypto.randomBytes(32).toString(\"hex\")'); exec node apps/web/server.js"]
    } : {}, each.key == "api" ? {
    healthCheck = { command = ["CMD-SHELL", "wget -q -O /dev/null http://127.0.0.1:4000/api/health || exit 1"], interval = 15, timeout = 5, retries = 3, startPeriod = 30 }
  } : {})])
}

output "migration" {
  value = {
    cluster = "lambda-staging"
    task    = aws_ecs_task_definition.task["migrate"].arn
    network = { awsvpcConfiguration = {
      subnets        = [for subnet in aws_subnet.app : subnet.id]
      securityGroups = [aws_security_group.trial["client"].id, data.aws_security_group.tier["migrate"].id]
      assignPublicIp = "DISABLED"
    } }
  }
}
