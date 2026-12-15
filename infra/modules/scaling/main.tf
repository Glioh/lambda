terraform {
  required_providers {
    aws = { source = "hashicorp/aws" }
  }
}

variable "cluster" { type = string }
variable "services" {
  type = map(object({
    name    = string
    minimum = number
    maximum = number
  }))
  validation {
    condition     = alltrue([for s in var.services : s.minimum >= 1 && s.maximum >= s.minimum && s.maximum <= 12])
    error_message = "Keep a warm task and cap each service at twelve."
  }
}
variable "api_label" { type = string }
variable "requests_per_minute" {
  type = number
  validation {
    condition     = var.requests_per_minute > 0
    error_message = "Supply a positive request target."
  }
}

resource "aws_appautoscaling_target" "service" {
  for_each           = var.services
  min_capacity       = each.value.minimum
  max_capacity       = each.value.maximum
  resource_id        = "service/${var.cluster}/${each.value.name}"
  scalable_dimension = "ecs:service:DesiredCount"
  service_namespace  = "ecs"
}

locals {
  policies = merge([for k, s in var.services : merge({
    "${k}-cpu"    = { service = k, metric = "ECSServiceAverageCPUUtilization", target = 60 }
    "${k}-memory" = { service = k, metric = "ECSServiceAverageMemoryUtilization", target = 75 }
    }, k == "api" ? {
    "api-requests" = { service = k, metric = "ALBRequestCountPerTarget", target = var.requests_per_minute }
  } : {})]...)
}

resource "aws_appautoscaling_policy" "pressure" {
  for_each           = local.policies
  name               = "${var.cluster}-${each.key}"
  policy_type        = "TargetTrackingScaling"
  resource_id        = aws_appautoscaling_target.service[each.value.service].resource_id
  scalable_dimension = aws_appautoscaling_target.service[each.value.service].scalable_dimension
  service_namespace  = "ecs"
  target_tracking_scaling_policy_configuration {
    target_value       = each.value.target
    scale_in_cooldown  = 300
    scale_out_cooldown = 30
    predefined_metric_specification {
      predefined_metric_type = each.value.metric
      resource_label         = each.key == "api-requests" ? var.api_label : null
    }
  }
}
