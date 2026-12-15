mock_provider "aws" {}

variables {
  account_id     = "123456789012"
  vpc_id         = "vpc-0123456789abcdef0"
  zone           = "us-east-2a"
  relay_group_id = "sg-0123456789abcdef0"
}

run "private_web" {
  command = apply

  assert {
    condition = (
      !aws_subnet.preview.map_public_ip_on_launch &&
      !aws_ecs_service.web.network_configuration[0].assign_public_ip &&
      one(aws_ecs_service.web.network_configuration[0].security_groups) == aws_security_group.web.id &&
      length(aws_ecs_service.web.load_balancer) == 0 &&
      aws_ecs_service.web.desired_count == 1
    )
    error_message = "The preview must use a single private task without a load balancer."
  }
  assert {
    condition = (
      length(aws_vpc_security_group_ingress_rule.private) == 2 &&
      aws_vpc_security_group_ingress_rule.private["relay"].security_group_id == aws_security_group.web.id &&
      aws_vpc_security_group_ingress_rule.private["relay"].referenced_security_group_id == var.relay_group_id &&
      aws_vpc_security_group_ingress_rule.private["relay"].from_port == 3000 &&
      aws_vpc_security_group_ingress_rule.private["relay"].to_port == 3000 &&
      aws_vpc_security_group_ingress_rule.private["pull"].security_group_id == aws_security_group.endpoints.id
    )
    error_message = "Only the private tunnel host should reach the web container."
  }
}
