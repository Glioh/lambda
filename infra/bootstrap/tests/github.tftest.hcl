mock_provider "aws" {}
variables { account_id = "123456789012" }
run "off_by_default" {
  command = plan
  assert {
    condition     = length(aws_iam_openid_connect_provider.github) == 0 && length(aws_iam_role.publisher) == 0
    error_message = "Ordinary bootstrap must not create deployment trust."
  }
}
run "publisher" {
  command = plan
  variables { enable_staging_publisher = true }
  assert {
    condition = jsondecode(aws_iam_role.publisher[0].assume_role_policy).Statement == [{
      Effect    = "Allow"
      Action    = "sts:AssumeRoleWithWebIdentity"
      Principal = { Federated = "arn:aws:iam::123456789012:oidc-provider/token.actions.githubusercontent.com" }
      Condition = { StringEquals = {
        "token.actions.githubusercontent.com:aud" = "sts.amazonaws.com"
        "token.actions.githubusercontent.com:sub" = "repo:Glioh/lambda:environment:aws-staging-publish"
      } }
    }]
    error_message = "Never accept branch, PR, fork or production subjects."
  }
  assert {
    condition     = length(jsondecode(aws_iam_role_policy.publisher[0].policy).Statement) == 2 && jsondecode(aws_iam_role_policy.publisher[0].policy).Statement[0].Action == "ecr:GetAuthorizationToken" && toset(jsondecode(aws_iam_role_policy.publisher[0].policy).Statement[1].Resource) == toset([for app in ["api", "web", "worker", "migrate"] : "arn:aws:ecr:us-east-2:123456789012:repository/lambda-staging/${app}"]) && alltrue([for a in jsondecode(aws_iam_role_policy.publisher[0].policy).Statement[1].Action : startswith(a, "ecr:") && !strcontains(a, "*") && !strcontains(a, "Delete")])
    error_message = "Limit publishing to the four staging repositories."
  }
}
