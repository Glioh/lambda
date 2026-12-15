# An operator-managed CONNECT proxy in the staging VPC must enforce the
# destination allowlist. No internet gateway or default route is added here.
variable "proxy_ipv4" {
  type        = string
  default     = null
  description = "Optional private address of the restricted staging HTTPS proxy on port 3128."
  validation {
    condition     = var.proxy_ipv4 == null ? true : can(cidrnetmask("${var.proxy_ipv4}/32")) && startswith(var.proxy_ipv4, "10.42.")
    error_message = "Only a private staging VPC proxy address is allowed."
  }
}

locals {
  connected = var.proxy_ipv4 != null
  consumers = local.connected ? toset(["api", "web"]) : toset([])
  proxy = local.connected ? {
    HTTPS_PROXY        = "http://${var.proxy_ipv4}:3128"
    NO_PROXY           = "localhost,127.0.0.1,.amazonaws.com"
    NODE_USE_ENV_PROXY = "1"
  } : {}
  identity_fields = ["WORKOS_CLIENT_ID", "WORKOS_API_KEY", "LAMBDA_OWNER_ID"]
  fields = {
    web = concat(local.identity_fields, ["WORKOS_COOKIE_PASSWORD"])
    api = concat(local.identity_fields, ["R2_ACCOUNT_ID", "R2_ACCESS_KEY_ID", "R2_SECRET_ACCESS_KEY", "R2_BUCKET_NAME"])
  }
}

data "aws_secretsmanager_secret" "provider" {
  for_each = local.consumers
  name     = "/lambda/staging/providers/${each.key}"
}

resource "aws_iam_role_policy" "provider" {
  for_each = local.consumers
  name     = "${local.name}-provider"
  role     = "lambda-staging-${each.key}-execution"
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "secretsmanager:GetSecretValue"
      Resource = data.aws_secretsmanager_secret.provider[each.key].arn
    }]
  })
}

resource "aws_vpc_security_group_egress_rule" "proxy" {
  for_each          = local.consumers
  security_group_id = aws_security_group.trial[each.key].id
  cidr_ipv4         = "${var.proxy_ipv4}/32"
  ip_protocol       = "tcp"
  from_port         = 3128
  to_port           = 3128
}
