mock_provider "aws" {}

variables {
  name  = "test"
  cidr  = "10.42.0.0/16"
  zones = ["us-east-2a", "us-east-2b"]
}

run "no_public_access" {
  command = plan

  assert {
    condition     = alltrue([for subnet in aws_subnet.private : !subnet.map_public_ip_on_launch])
    error_message = "Private subnets must not assign public addresses."
  }

  assert {
    condition     = length(aws_route_table_association.private) == 4 && alltrue([for table in aws_route_table.private : length(table.route) == 0])
    error_message = "The initial staging network must have only local routing."
  }
}

run "reject_one_zone" {
  command = plan
  variables {
    zones = ["us-east-2a", "us-east-2a"]
  }
  expect_failures = [var.zones]
}
