mock_provider "aws" {}
variables { environment = "staging" }
run "fixed_dimensions" {
  command = plan
  assert {
    condition     = length(local.panels) == 14 && alltrue(flatten([for w in jsondecode(aws_cloudwatch_dashboard.harness.dashboard_body).widgets : [for m in w.properties.metrics : m[0] == "Lambda/Harness" && m[2] == "Environment" && m[3] == "staging" && length(m) == 5]]))
    error_message = "Dashboard queries must use one environment dimension."
  }
}
