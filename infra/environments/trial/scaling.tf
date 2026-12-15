module "scaling" {
  source  = "../../modules/scaling"
  cluster = "lambda-staging"
  services = { for key, svc in aws_ecs_service.app : key => {
    name    = svc.name
    minimum = 1
    maximum = 2
  } }
  api_label           = "${aws_lb.api.arn_suffix}/${aws_lb_target_group.api.arn_suffix}"
  requests_per_minute = 120
}
