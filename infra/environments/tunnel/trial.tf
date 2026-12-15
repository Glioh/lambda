variable "trial_web" {
  type    = bool
  default = false
  validation {
    condition     = !(var.trial_web && var.preview_web)
    error_message = "Choose only one temporary target."
  }
}

data "aws_security_group" "trial" {
  count  = var.trial_web ? 1 : 0
  name   = "lambda-staging-trial-web"
  vpc_id = data.aws_subnet.private.vpc_id
}

resource "aws_vpc_security_group_ingress_rule" "trial" {
  count                        = var.trial_web ? 1 : 0
  security_group_id            = data.aws_security_group.trial[0].id
  referenced_security_group_id = aws_security_group.probe.id
  ip_protocol                  = "tcp"
  from_port                    = 3000
  to_port                      = 3000
}

resource "aws_vpc_security_group_egress_rule" "trial" {
  count                        = var.trial_web ? 1 : 0
  security_group_id            = aws_security_group.probe.id
  referenced_security_group_id = data.aws_security_group.trial[0].id
  ip_protocol                  = "tcp"
  from_port                    = 3000
  to_port                      = 3000
}
