# Enable only after configuring the protected environment in GitHub.
variable "enable_staging_publisher" {
  type     = bool
  default  = false
  nullable = false
}

locals {
  github          = "token.actions.githubusercontent.com"
  publisher_count = var.enable_staging_publisher ? 1 : 0
}

resource "aws_iam_openid_connect_provider" "github" {
  count          = local.publisher_count
  url            = "https://${local.github}"
  client_id_list = ["sts.amazonaws.com"]
}

resource "aws_iam_role" "publisher" {
  count      = local.publisher_count
  name       = "lambda-staging-github-publish"
  depends_on = [aws_iam_openid_connect_provider.github]
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRoleWithWebIdentity"
      Principal = { Federated = "arn:aws:iam::${var.account_id}:oidc-provider/${local.github}" }
      Condition = { StringEquals = {
        "${local.github}:aud" = "sts.amazonaws.com"
        "${local.github}:sub" = "repo:Glioh/lambda:environment:aws-staging-publish"
      } }
    }]
  })
}

resource "aws_iam_role_policy" "publisher" {
  count = local.publisher_count
  name  = "publish-staging-images"
  role  = aws_iam_role.publisher[0].id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      { Effect = "Allow", Action = "ecr:GetAuthorizationToken", Resource = "*" },
      {
        Effect = "Allow"
        Action = [
          "ecr:BatchCheckLayerAvailability", "ecr:BatchGetImage", "ecr:CompleteLayerUpload",
          "ecr:DescribeImages", "ecr:DescribeImageScanFindings", "ecr:InitiateLayerUpload",
          "ecr:PutImage", "ecr:UploadLayerPart"
        ]
        Resource = [for app in ["api", "migrate", "web", "worker"] : "arn:aws:ecr:us-east-2:${var.account_id}:repository/lambda-staging/${app}"]
      }
    ]
  })
}
