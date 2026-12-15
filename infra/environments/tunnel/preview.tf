variable "preview_web" {
  description = "Supervised, temporary frontend smoke test. Destroy the entire tunnel root afterwards."
  type        = bool
  default     = false
}

module "preview" {
  count          = var.preview_web ? 1 : 0
  source         = "../../modules/private-preview"
  account_id     = var.account_id
  vpc_id         = data.aws_subnet.private.vpc_id
  zone           = data.aws_subnet.private.availability_zone
  relay_group_id = aws_security_group.probe.id
}
