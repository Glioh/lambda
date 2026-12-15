resource "aws_ecr_repository" "images" {
  for_each             = toset(["web", "api", "worker", "migrate"])
  name                 = "lambda-production/${each.key}"
  image_tag_mutability = "IMMUTABLE"
  force_delete         = false

  image_scanning_configuration {
    scan_on_push = true
  }
}

locals {
  execution_trust = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ecs-tasks.amazonaws.com" }
      Action    = "sts:AssumeRole"
      Condition = {
        StringEquals = { "aws:SourceAccount" = var.account_id }
        ArnLike      = { "aws:SourceArn" = "arn:aws:ecs:us-east-2:${var.account_id}:*" }
      }
    }]
  })
}

resource "aws_cloudwatch_log_group" "service" {
  for_each          = aws_ecr_repository.images
  name              = "/lambda/production/${each.key}"
  retention_in_days = 30
}

resource "aws_iam_role" "execution" {
  for_each           = aws_ecr_repository.images
  name               = "lambda-production-${each.key}-execution"
  assume_role_policy = local.execution_trust
}

resource "aws_iam_role_policy" "execution" {
  for_each = aws_ecr_repository.images
  name     = "pull-and-log"
  role     = aws_iam_role.execution[each.key].name
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = "ecr:GetAuthorizationToken"
        Resource = "*"
        Condition = {
          StringEquals = { "aws:RequestedRegion" = "us-east-2" }
        }
      },
      {
        Effect   = "Allow"
        Action   = ["ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"]
        Resource = each.value.arn
      },
      {
        Effect   = "Allow"
        Action   = ["logs:CreateLogStream", "logs:PutLogEvents"]
        Resource = "arn:aws:logs:us-east-2:${var.account_id}:log-group:${aws_cloudwatch_log_group.service[each.key].name}:log-stream:*"
      }
    ]
  })
}

output "execution" {
  value = { for name, role in aws_iam_role.execution : name => {
    role_arn  = role.arn
    log_group = aws_cloudwatch_log_group.service[name].name
  } }
}
