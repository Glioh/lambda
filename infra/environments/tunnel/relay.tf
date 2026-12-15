# Short, operator-only validation before starting any application tasks.
variable "check_relay" {
  type    = bool
  default = false
  validation {
    condition     = !var.check_relay || (!var.trial_web && !var.preview_web)
    error_message = "Choose a single forwarding destination."
  }
}
data "aws_security_group" "relay" {
  count  = var.check_relay ? 1 : 0
  name   = "lambda-staging-trial-relay"
  vpc_id = data.aws_subnet.private.vpc_id
}
resource "aws_vpc_security_group_ingress_rule" "relay" {
  count                        = var.check_relay ? 1 : 0
  security_group_id            = data.aws_security_group.relay[0].id
  referenced_security_group_id = aws_security_group.probe.id
  ip_protocol                  = "tcp"
  from_port                    = 3128
  to_port                      = 3128
}
resource "aws_vpc_security_group_egress_rule" "relay" {
  count                        = var.check_relay ? 1 : 0
  security_group_id            = aws_security_group.probe.id
  referenced_security_group_id = data.aws_security_group.relay[0].id
  ip_protocol                  = "tcp"
  from_port                    = 3128
  to_port                      = 3128
}
