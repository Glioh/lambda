mock_provider "aws" {}

variables {
  account_id = "123456789012"
}

run "private_foundation" {
  command = plan

  assert {
    condition = alltrue([
      for tier in ["app", "db"] :
      toset([for s in output.network.subnets : s.zone if s.tier == tier]) == toset(["us-east-2a", "us-east-2b"])
    ])
    error_message = "Each tier needs both Ohio zones."
  }

  assert {
    condition     = length(distinct([for s in output.network.subnets : s.cidr])) == 4
    error_message = "The four equal-sized subnet ranges must be distinct."
  }

  assert {
    condition     = length(aws_ecr_repository.images) == 4 && alltrue([for repo in aws_ecr_repository.images : repo.image_tag_mutability == "IMMUTABLE" && !repo.force_delete])
    error_message = "Preserve immutable release images for all four builds."
  }
}

run "reject_invalid_account" {
  command = plan
  variables {
    account_id = "invalid"
  }
  expect_failures = [var.account_id]
}
