mock_provider "aws" {
  mock_data "aws_vpc" { defaults = { id = "vpc-12345678901234567" } }
  mock_data "aws_subnets" { defaults = { ids = ["subnet-00112233445566778", "subnet-10112233445566778"] } }
  mock_resource "aws_db_instance" {
    defaults = { master_user_secret = [{ secret_arn = "arn:aws:secretsmanager:us-east-2:123456789012:secret:trial-abcdef" }] }
  }
}
variables { account_id = "123456789012" }
run "offline_first" {
  command = plan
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
