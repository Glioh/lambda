mock_provider "aws" {
  mock_data "aws_vpc" { defaults = { id = "vpc-12345678901234567" } }
  mock_data "aws_subnets" { defaults = { ids = ["subnet-00112233445566778", "subnet-10112233445566778"] } }
  mock_resource "aws_db_instance" {
    override_during = plan
    defaults        = { endpoint = "example.invalid:5432", master_user_secret = [{ secret_arn = "arn:aws:secretsmanager:us-east-2:123456789012:secret:trial-abcdef" }] }
  }
}
variables { account_id = "123456789012" }
run "offline_first" {
  command = plan
  assert {
    condition     = startswith(local.environment.api.DATABASE_URL, "postgresql://lambda_trial_api@") && length(local.injected.api) == 1 && length(local.injected.migrate) == 2 && length(local.injected.web) == 0 && length(local.injected.worker) == 0
    error_message = "Only migrations can use the RDS master login."
  }
  assert {
    condition     = length(aws_ecs_service.app) == 0 && length(aws_db_instance.restore) == 0 && aws_lb.api.internal && !aws_db_instance.trial.publicly_accessible && aws_db_instance.trial.storage_encrypted
    error_message = "Keep services offline until migration. Never expose the database or load balancer."
  }
  assert {
    condition     = !contains(keys(aws_iam_role_policy.database), "web") && !contains(keys(local.environment.web), "DATABASE_URL") && length(aws_vpc_endpoint.private) == 7
    error_message = "Do not grant database access to the frontend."
  }
}
run "private_mixed_services" {
  command = plan
  variables { serve = true }
  assert {
    condition     = length(aws_ecs_service.app) == 2 && alltrue([for svc in aws_ecs_service.app : !one(svc.network_configuration).assign_public_ip]) && contains(aws_ecs_task_definition.task["api"].requires_compatibilities, "EC2") && contains(aws_ecs_task_definition.task["web"].requires_compatibilities, "FARGATE")
    error_message = "Private services must retain the intended launch types."
  }
}
run "reject_public_proxy" {
  command = plan
  variables { proxy_ipv4 = "203.0.113.10" }
  expect_failures = [var.proxy_ipv4]
}
run "restricted_egress" {
  command = plan
  variables { proxy_ipv4 = "10.42.5.30" }
  assert {
    condition     = length(aws_vpc_security_group_egress_rule.proxy) == 2 && alltrue([for r in aws_vpc_security_group_egress_rule.proxy : r.cidr_ipv4 == "10.42.5.30/32" && r.from_port == 3128 && r.to_port == 3128]) && !contains(local.fields.web, "R2_SECRET_ACCESS_KEY") && !contains(keys(local.environment.web), "WORKOS_API_KEY")
    error_message = "Permit only the selected private proxy. Web must receive no R2 credential."
  }
}
