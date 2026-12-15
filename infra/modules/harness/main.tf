terraform {
  required_providers {
    aws = { source = "hashicorp/aws" }
  }
}

variable "environment" {
  type = string
  validation {
    condition     = contains(["staging", "production"], var.environment)
    error_message = "Select a supported environment."
  }
}

locals {
  counts = {
    "Run lifecycle"       = ["Starts", "ReplayedStarts", "Runs", "Succeeded", "Failed", "Incomplete", "Cancelled", "BudgetExhausted", "Superseded"]
    "Provider attempts"   = ["Invocations", "InvocationErrors", "ProviderFailures", "Throttles", "IncompleteUsage"]
    "Known token usage"   = ["InputTokens", "OutputTokens"]
    "Tools and approvals" = ["ToolRequests", "ToolDispatches", "ToolErrors", "Approved", "Denied"]
    "Temporal attempts"   = ["Activities", "ActivityRetries", "ActivityErrors", "QueueSampleErrors"]
    "Chat delivery"       = ["ChatStreams", "Interruptions"]
  }
  latency = ["RunDuration", "ModelDuration", "ToolDuration", "QueueDelay", "ActivityDuration", "ChatDuration", "FirstToken"]
  panels = concat(
    [for title, names in local.counts : { title = title, metrics = [for name in names : [name, "Sum"]] }],
    [{ title = "Approximate agent queue depth", metrics = [for name in ["WorkflowBacklog", "ActivityBacklog"] : [name, "Maximum"]] }],
    [for name in local.latency : { title = "${name} (ms)", metrics = [for stat in ["p50", "p95", "p99"] : [name, stat]] }]
  )
}

resource "aws_cloudwatch_dashboard" "harness" {
  dashboard_name = "lambda-${var.environment}-harness"
  dashboard_body = jsonencode({
    widgets = [for i, p in local.panels : {
      type   = "metric"
      x      = i % 2 * 12
      y      = floor(i / 2) * 6
      width  = 12
      height = 6
      properties = {
        title   = p.title
        region  = "us-east-2"
        period  = 60
        view    = "timeSeries"
        metrics = [for m in p.metrics : ["Lambda/Harness", m[0], "Environment", var.environment, { stat = m[1], label = "${m[0]} ${m[1]}" }]]
      }
    }]
  })
}
output "dashboard" { value = aws_cloudwatch_dashboard.harness.dashboard_name }
