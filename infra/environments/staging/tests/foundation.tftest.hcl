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

run "only_internal_service_connections" {
  command = apply

  assert {
    condition     = length(aws_default_security_group.closed.ingress) == 0 && length(aws_default_security_group.closed.egress) == 0
    error_message = "The default group must grant no access."
  }

  assert {
    condition = toset([
      for rule in aws_vpc_security_group_ingress_rule.internal :
      "${rule.referenced_security_group_id}:${rule.security_group_id}:${rule.ip_protocol}:${rule.from_port}-${rule.to_port}"
      ]) == toset([
      "${output.security_groups.web}:${output.security_groups.api}:tcp:4000-4000",
      "${output.security_groups.api}:${output.security_groups.db}:tcp:5432-5432",
      "${output.security_groups.worker}:${output.security_groups.db}:tcp:5432-5432",
      "${output.security_groups.migrate}:${output.security_groups.db}:tcp:5432-5432",
    ])
    error_message = "Only the web-to-API and three PostgreSQL connections are permitted."
  }

  assert {
    condition = length(aws_vpc_security_group_egress_rule.internal) == 4 && alltrue([
      for key, rule in aws_vpc_security_group_egress_rule.internal :
      rule.security_group_id == aws_vpc_security_group_ingress_rule.internal[key].referenced_security_group_id &&
      rule.referenced_security_group_id == aws_vpc_security_group_ingress_rule.internal[key].security_group_id &&
      rule.ip_protocol == "tcp" && rule.from_port == aws_vpc_security_group_ingress_rule.internal[key].from_port &&
      rule.to_port == rule.from_port
    ])
    error_message = "Outbound permissions must match the internal inbound permissions."
  }
}
