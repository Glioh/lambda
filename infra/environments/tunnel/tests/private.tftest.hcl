mock_provider "aws" {}

variables {
  account_id = "123456789012"
}

run "loopback_probe" {
  command = apply
  assert {
    condition = (
      !aws_instance.probe.associate_public_ip_address &&
      aws_instance.probe.metadata_options[0].http_tokens == "required" &&
      aws_instance.probe.root_block_device[0].encrypted &&
      aws_instance.probe.root_block_device[0].delete_on_termination &&
      aws_instance.probe.instance_initiated_shutdown_behavior == "terminate" &&
      aws_instance.probe.instance_type == "t3.micro" &&
      aws_instance.probe.credit_specification[0].cpu_credits == "standard"
    )
    error_message = "The probe must be private, require IMDSv2 and terminate with its encrypted disk."
  }
  assert {
    condition = (
      length(aws_vpc_endpoint.agent) == 2 &&
      alltrue([for endpoint in aws_vpc_endpoint.agent :
        endpoint.private_dns_enabled && length(endpoint.subnet_ids) == 1 &&
        one(endpoint.security_group_ids) == aws_security_group.endpoint.id
      ]) &&
      aws_vpc_security_group_egress_rule.agent.referenced_security_group_id == aws_security_group.endpoint.id &&
      aws_vpc_security_group_ingress_rule.endpoint.referenced_security_group_id == aws_security_group.probe.id &&
      aws_vpc_security_group_egress_rule.agent.from_port == 443 &&
      aws_vpc_security_group_egress_rule.agent.to_port == 443 &&
      aws_vpc_security_group_ingress_rule.endpoint.from_port == 443 &&
      aws_vpc_security_group_ingress_rule.endpoint.to_port == 443
    )
    error_message = "Limit the probe to the two private Session Manager endpoints over HTTPS."
  }
}
run "check_relay" {
  command = apply
  variables { check_relay = true }
  assert {
    condition     = !aws_instance.probe.associate_public_ip_address && aws_vpc_security_group_ingress_rule.relay[0].referenced_security_group_id == aws_security_group.probe.id && aws_vpc_security_group_egress_rule.relay[0].from_port == 3128 && aws_vpc_security_group_egress_rule.relay[0].to_port == 3128 && length(aws_vpc_security_group_egress_rule.trial) == 0
    error_message = "Only permit the private relay port in preflight mode."
  }
}
