mock_provider "aws" {}
variables {
  cluster             = "example"
  api_label           = "app/example/0123456789abcdef/targetgroup/example/0123456789abcdef"
  requests_per_minute = 120
  services = {
    web    = { name = "web", minimum = 1, maximum = 2 }
    api    = { name = "api", minimum = 1, maximum = 2 }
    worker = { name = "worker", minimum = 1, maximum = 2 }
  }
}
run "independent" {
  command = plan
  assert {
    condition     = length(aws_appautoscaling_target.service) == 3 && length(aws_appautoscaling_policy.pressure) == 7 && aws_appautoscaling_policy.pressure["api-requests"].resource_id == "service/example/api"
    error_message = "All services need independent guards. Only the API receives ALB pressure."
  }
}
run "reject_unbounded" {
  command = plan
  variables { services = { api = { name = "api", minimum = 1, maximum = 99 } } }
  expect_failures = [var.services]
}
