# Staging is private. There is deliberately no ingress to the web tier.
resource "aws_default_security_group" "closed" {
  vpc_id  = module.network.topology.vpc_id
  ingress = []
  egress  = []
  tags    = { Name = "lambda-staging-default-deny" }
}

resource "aws_security_group" "tier" {
  for_each    = toset(["web", "api", "worker", "migrate", "db"])
  name        = "lambda-staging-${each.key}"
  description = "Private Lambda staging ${each.key} traffic"
  vpc_id      = module.network.topology.vpc_id
}

locals {
  connections = {
    web_api    = { source = "web", destination = "api", port = 4000 }
    api_db     = { source = "api", destination = "db", port = 5432 }
    worker_db  = { source = "worker", destination = "db", port = 5432 }
    migrate_db = { source = "migrate", destination = "db", port = 5432 }
  }
}

resource "aws_vpc_security_group_ingress_rule" "internal" {
  for_each                     = local.connections
  security_group_id            = aws_security_group.tier[each.value.destination].id
  referenced_security_group_id = aws_security_group.tier[each.value.source].id
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}

resource "aws_vpc_security_group_egress_rule" "internal" {
  for_each                     = local.connections
  security_group_id            = aws_security_group.tier[each.value.source].id
  referenced_security_group_id = aws_security_group.tier[each.value.destination].id
  ip_protocol                  = "tcp"
  from_port                    = each.value.port
  to_port                      = each.value.port
}

output "security_groups" {
  value = { for tier, group in aws_security_group.tier : tier => group.id }
}
