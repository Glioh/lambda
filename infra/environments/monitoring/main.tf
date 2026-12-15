locals {
  name    = "lambda-staging-trial"
  topic   = "arn:aws:sns:us-east-2:${var.account_id}:${local.name}"
  queue   = "arn:aws:sqs:us-east-2:${var.account_id}:${local.name}"
  alb     = { LoadBalancer = data.aws_lb.api.arn_suffix }
  db      = { DBInstanceIdentifier = local.name }
  harness = { Environment = "staging" }
  metrics = {
    "first-token"       = ["Lambda/Harness", "FirstToken", "p95", 2000, local.harness]
    "interruptions"     = ["Lambda/Harness", "Interruptions", "Sum", 3, local.harness]
    "throttles"         = ["Lambda/Harness", "Throttles", "Sum", 1, local.harness]
    "queue-delay"       = ["Lambda/Harness", "QueueDelay", "p95", 5000, local.harness]
    "activity-backlog"  = ["Lambda/Harness", "ActivityBacklog", "Maximum", 20, local.harness]
    "workflow-backlog"  = ["Lambda/Harness", "WorkflowBacklog", "Maximum", 20, local.harness]
    "queue-unavailable" = ["Lambda/Harness", "QueueSampleErrors", "Sum", 1, local.harness]
    "failed-runs"       = ["Lambda/Harness", "Failed", "Sum", 2, local.harness]
    "tool-errors"       = ["Lambda/Harness", "ToolErrors", "Sum", 3, local.harness]
    "alb-errors"        = ["AWS/ApplicationELB", "HTTPCode_ELB_5XX_Count", "Sum", 1, local.alb]
    "api-errors"        = ["AWS/ApplicationELB", "HTTPCode_Target_5XX_Count", "Sum", 1, local.alb]
    "unhealthy"         = ["AWS/ApplicationELB", "UnHealthyHostCount", "Maximum", 1, merge(local.alb, { TargetGroup = data.aws_lb_target_group.api.arn_suffix })]
    "connections"       = ["AWS/RDS", "DatabaseConnections", "Maximum", 30, local.db]
    "database-cpu"      = ["AWS/RDS", "CPUUtilization", "Average", 80, local.db]
    "hosts"             = ["AWS/AutoScaling", "GroupInServiceInstances", "Maximum", 2, { AutoScalingGroupName = local.name }]
    "api-cpu"           = ["AWS/ECS", "CPUUtilization", "Average", 85, { ClusterName = "lambda-staging", ServiceName = "${local.name}-api" }]
    "web-memory"        = ["AWS/ECS", "MemoryUtilization", "Average", 85, { ClusterName = "lambda-staging", ServiceName = "${local.name}-web" }]
  }
}

data "aws_lb" "api" { name = local.name }
data "aws_lb_target_group" "api" { name = local.name }

resource "aws_sns_topic" "alerts" {
  name = local.name
}

resource "aws_sqs_queue" "alerts" {
  name                      = local.name
  sqs_managed_sse_enabled   = true
  message_retention_seconds = 3600
}

resource "aws_sqs_queue_policy" "alerts" {
  queue_url = aws_sqs_queue.alerts.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "sns.amazonaws.com" }
      Action    = "sqs:SendMessage"
      Resource  = local.queue
      Condition = { ArnEquals = { "aws:SourceArn" = local.topic } }
    }]
  })
}

resource "aws_sns_topic_subscription" "alerts" {
  topic_arn  = aws_sns_topic.alerts.arn
  protocol   = "sqs"
  endpoint   = aws_sqs_queue.alerts.arn
  depends_on = [aws_sqs_queue_policy.alerts]
}

resource "aws_cloudwatch_metric_alarm" "signal" {
  for_each            = local.metrics
  alarm_name          = "${local.name}-${each.key}"
  namespace           = each.value[0]
  metric_name         = each.value[1]
  statistic           = startswith(each.value[2], "p") ? null : each.value[2]
  extended_statistic  = startswith(each.value[2], "p") ? each.value[2] : null
  threshold           = each.value[3]
  dimensions          = each.value[4]
  period              = 60
  evaluation_periods  = 2
  comparison_operator = "GreaterThanOrEqualToThreshold"
  treat_missing_data  = "notBreaching"
  alarm_actions       = [aws_sns_topic.alerts.arn]
  depends_on          = [aws_sns_topic_subscription.alerts]
}

resource "aws_cloudwatch_dashboard" "trial" {
  dashboard_name = local.name
  dashboard_body = jsonencode({
    widgets = [for key, m in local.metrics : {
      type   = "metric"
      width  = 12
      height = 6
      properties = {
        title   = key
        region  = "us-east-2"
        period  = 60
        stat    = m[2]
        metrics = [concat([m[0], m[1]], flatten([for k, v in m[4] : [k, v]]))]
      }
    }]
  })
}

output "alarms" { value = { for k, v in aws_cloudwatch_metric_alarm.signal : k => v.arn } }
output "queue_url" { value = aws_sqs_queue.alerts.id }
