terraform {
  required_providers {
    aws = { source = "hashicorp/aws" }
  }
}

variable "name" { type = string }
variable "cluster" { type = string }
variable "subnets" { type = list(string) }
variable "security_groups" { type = list(string) }
variable "production" { type = bool }
variable "ami_id" { type = string }

resource "aws_iam_role" "host" {
  name = "${var.name}-ecs-host"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Action    = "sts:AssumeRole"
      Principal = { Service = "ec2.amazonaws.com" }
      Effect    = "Allow"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "ecs" {
  role       = aws_iam_role.host.name
  policy_arn = "arn:aws:iam::aws:policy/service-role/AmazonEC2ContainerServiceforEC2Role"
}

resource "aws_iam_instance_profile" "host" {
  name = aws_iam_role.host.name
  role = aws_iam_role.host.name
}

resource "aws_launch_template" "host" {
  name_prefix   = "${var.name}-"
  image_id      = var.ami_id
  instance_type = var.production ? "m6i.large" : "t3.small"
  user_data = base64encode(<<-SH
    #!/bin/bash
    cat >>/etc/ecs/ecs.config <<'CONFIG'
    ECS_CLUSTER=${var.cluster}
    ECS_ENABLE_AWSLOGS_EXECUTIONROLE_OVERRIDE=true
    ECS_AWSVPC_BLOCK_IMDS=true
    ECS_ENABLE_TASK_IAM_ROLE=true
    CONFIG
  SH
  )
  iam_instance_profile {
    name = aws_iam_instance_profile.host.name
  }
  network_interfaces {
    associate_public_ip_address = false
    security_groups             = var.security_groups
  }
  metadata_options {
    http_tokens                 = "required"
    http_put_response_hop_limit = 1
  }
  block_device_mappings {
    device_name = "/dev/xvda"
    ebs {
      encrypted             = true
      delete_on_termination = true
      volume_type           = "gp3"
      volume_size           = 30
    }
  }
  dynamic "credit_specification" {
    for_each = var.production ? [] : [1]
    content {
      cpu_credits = "standard"
    }
  }
}

resource "aws_autoscaling_group" "api" {
  depends_on                = [aws_iam_role_policy_attachment.ecs]
  name                      = var.name
  vpc_zone_identifier       = var.subnets
  min_size                  = var.production ? 2 : 0
  desired_capacity          = var.production ? 2 : 0
  max_size                  = var.production ? 8 : 2
  enabled_metrics           = ["GroupInServiceInstances", "GroupDesiredCapacity"]
  protect_from_scale_in     = true
  wait_for_capacity_timeout = "0"
  launch_template {
    id      = aws_launch_template.host.id
    version = aws_launch_template.host.latest_version
  }
  tag {
    key                 = "AmazonECSManaged"
    value               = ""
    propagate_at_launch = true
  }
  tag {
    key                 = "Name"
    value               = var.name
    propagate_at_launch = true
  }
  lifecycle {
    ignore_changes = [desired_capacity]
  }
}

resource "aws_ecs_capacity_provider" "api" {
  name = var.name
  auto_scaling_group_provider {
    auto_scaling_group_arn         = aws_autoscaling_group.api.arn
    managed_termination_protection = "ENABLED"
    managed_draining               = "ENABLED"
    managed_scaling {
      status                    = "ENABLED"
      target_capacity           = var.production ? 80 : 100
      minimum_scaling_step_size = 1
      maximum_scaling_step_size = var.production ? 2 : 1
      instance_warmup_period    = 120
    }
  }
}

resource "aws_ecs_cluster_capacity_providers" "mixed" {
  cluster_name       = var.cluster
  capacity_providers = ["FARGATE", aws_ecs_capacity_provider.api.name]
  default_capacity_provider_strategy {
    capacity_provider = "FARGATE"
    weight            = 1
  }
}

output "provider_name" {
  value      = aws_ecs_capacity_provider.api.name
  depends_on = [aws_ecs_cluster_capacity_providers.mixed]
}

output "group_name" {
  value = aws_autoscaling_group.api.name
}
