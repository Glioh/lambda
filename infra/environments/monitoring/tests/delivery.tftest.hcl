mock_provider "aws" {}
variables { account_id = "123456789012" }
run "private_delivery" {
  command = plan
  assert {
    condition     = aws_sqs_queue.alerts.sqs_managed_sse_enabled && jsondecode(aws_sqs_queue_policy.alerts.policy).Statement[0].Condition.ArnEquals["aws:SourceArn"] == local.topic && aws_sns_topic_subscription.alerts.protocol == "sqs" && length(aws_cloudwatch_metric_alarm.signal) == 17 && aws_cloudwatch_metric_alarm.signal["first-token"].extended_statistic == "p95" && aws_cloudwatch_metric_alarm.signal["activity-backlog"].statistic == "Maximum"
    error_message = "Alerts must go to the private encrypted queue from the trial topic."
  }
}
