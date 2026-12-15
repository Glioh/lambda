mock_provider "aws" {}
variables {
  name            = "example"
  cluster         = "example"
  subnets         = ["subnet-00112233445566778", "subnet-10112233445566778"]
  security_groups = ["sg-00112233445566778"]
  ami_id          = "ami-00112233445566778"
  production      = false
}
run "bounded_private_hosts" {
  command = plan
  assert {
    condition     = aws_autoscaling_group.api.min_size == 0 && aws_autoscaling_group.api.max_size == 2 && aws_autoscaling_group.api.protect_from_scale_in && one(aws_ecs_capacity_provider.api.auto_scaling_group_provider).managed_draining == "ENABLED"
    error_message = "Trials scale from zero with a two-host ceiling and managed draining."
  }
  assert {
    condition     = one(aws_launch_template.host.metadata_options).http_tokens == "required" && tostring(one(aws_launch_template.host.network_interfaces).associate_public_ip_address) == "false" && tostring(one(one(aws_launch_template.host.block_device_mappings).ebs).encrypted) == "true"
    error_message = "Require IMDSv2, encrypted storage and private addressing."
  }
}
run "production" {
  command = plan
  variables { production = true }
  assert {
    condition     = aws_autoscaling_group.api.min_size == 2 && aws_autoscaling_group.api.max_size == 8
    error_message = "Production must retain warm, bounded capacity."
  }
}
