# Write-only input keeps the generated password out of plans and state.
ephemeral "aws_secretsmanager_random_password" "api" {
  password_length     = 48
  exclude_punctuation = true
}

resource "aws_secretsmanager_secret" "api" {
  name_prefix             = "${local.name}-api-"
  recovery_window_in_days = 0
}

resource "aws_secretsmanager_secret_version" "api" {
  secret_id                = aws_secretsmanager_secret.api.id
  secret_string_wo         = ephemeral.aws_secretsmanager_random_password.api.random_password
  secret_string_wo_version = 1
}

locals {
  injected = {
    web    = []
    worker = []
    api    = [{ name = "PGPASSWORD", valueFrom = aws_secretsmanager_secret.api.arn }]
    migrate = [
      { name = "PGPASSWORD", valueFrom = "${local.db_secret}:password::" },
      { name = "TRIAL_API_PASSWORD", valueFrom = aws_secretsmanager_secret.api.arn }
    ]
  }
}
