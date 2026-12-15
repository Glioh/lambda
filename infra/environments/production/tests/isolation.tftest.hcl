mock_provider "aws" {}
variables {
  account_id         = "123456789012"
  staging_account_id = "123456789013"
  ami_id             = "ami-00112233445566778"
}
run "separate_accounts" {
  command = plan
  variables { staging_account_id = "123456789012" }
  expect_failures = [var.staging_account_id]
}
run "protected_database" {
  command = plan
  assert {
    condition     = aws_db_instance.db.multi_az && aws_db_instance.db.storage_encrypted && aws_db_instance.db.deletion_protection && !aws_db_instance.db.publicly_accessible && !aws_db_instance.db.skip_final_snapshot && aws_db_instance.db.backup_retention_period >= 14
    error_message = "Require a private, encrypted and recoverable production database."
  }
  assert {
    condition     = alltrue([for hop in local.hops : hop.to != "web" && hop.to != "host" && hop.port != 22])
    error_message = "No browser or SSH ingress in the private baseline."
  }
}
run "private_rollout" {
  command = plan
  variables {
    activate = true
    digests  = { for name in ["web", "api", "worker", "migrate"] : name => "sha256:${sha256(name)}" }
  }
  assert {
    condition     = length(aws_ecs_service.app) == 3 && !contains(keys(aws_ecs_service.app), "migrate") && contains(aws_ecs_task_definition.app["worker"].requires_compatibilities, "FARGATE") && alltrue([for s in aws_ecs_service.app : !one(s.network_configuration).assign_public_ip])
    error_message = "Keep migrations one-shot and all three services private."
  }
  assert {
    condition     = !contains(local.fields.web, "PGPASSWORD") && !contains(local.fields.web, "R2_SECRET_ACCESS_KEY") && length(aws_iam_role.task) == 4 && length(aws_iam_role.execution) == 4
    error_message = "Separate app roles and prohibit backend credentials in web."
  }
}
