mock_provider "aws" {}

variables {
  account_id = "123456789012"
}

run "scoped_execution" {
  command = apply

  assert {
    condition = alltrue([
      for role in aws_iam_role.execution :
      jsondecode(role.assume_role_policy).Statement[0].Principal.Service == "ecs-tasks.amazonaws.com" &&
      jsondecode(role.assume_role_policy).Statement[0].Condition.StringEquals["aws:SourceAccount"] == var.account_id &&
      jsondecode(role.assume_role_policy).Statement[0].Condition.ArnLike["aws:SourceArn"] == "arn:aws:ecs:us-east-2:${var.account_id}:*"
    ])
    error_message = "Only staging account ECS tasks in Ohio may assume execution roles."
  }

  assert {
    condition = length(aws_iam_role_policy.execution) == 4 && alltrue([
      for name, policy in aws_iam_role_policy.execution :
      policy.role == aws_iam_role.execution[name].name &&
      length(jsondecode(policy.policy).Statement) == 3 &&
      jsondecode(policy.policy).Statement[0].Action == "ecr:GetAuthorizationToken" &&
      jsondecode(policy.policy).Statement[1].Resource == aws_ecr_repository.images[name].arn &&
      jsondecode(policy.policy).Statement[2].Resource == "arn:aws:logs:us-east-2:${var.account_id}:log-group:/lambda/staging/${name}:log-stream:*" &&
      aws_cloudwatch_log_group.service[name].retention_in_days == 7
    ])
    error_message = "Each workload must pull from its own repository and write only its own short-lived logs."
  }
}
