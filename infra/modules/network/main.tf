terraform {
  required_providers {
    aws = {
      source = "hashicorp/aws"
    }
  }
}

variable "name" {
  type = string
}

variable "cidr" {
  type = string
}

variable "zones" {
  type = list(string)
  validation {
    condition     = length(var.zones) == 2 && length(distinct(var.zones)) == 2
    error_message = "Choose two distinct availability zones."
  }
}

locals {
  # Reserve separate address ranges so future edge subnets can be added without renumbering.
  subnets = merge([
    for tier, offset in { app = 0, db = 8 } : {
      for index, zone in var.zones : "${tier}-${zone}" => {
        zone = zone
        tier = tier
        cidr = cidrsubnet(var.cidr, 4, offset + index)
      }
    }
  ]...)
}

resource "aws_vpc" "this" {
  cidr_block           = var.cidr
  enable_dns_support   = true
  enable_dns_hostnames = true
  tags                 = { Name = var.name }
}

resource "aws_subnet" "private" {
  for_each                = local.subnets
  vpc_id                  = aws_vpc.this.id
  cidr_block              = each.value.cidr
  availability_zone       = each.value.zone
  map_public_ip_on_launch = false
  tags                    = { Name = "${var.name}-${each.key}", Tier = each.value.tier }
}

# Separate route tables keep future application egress out of the database tier.
resource "aws_route_table" "private" {
  for_each = local.subnets
  vpc_id   = aws_vpc.this.id
  route    = each.value.tier == "app" && var.private_layers ? null : []
  tags     = { Name = "${var.name}-${each.key}" }
}

resource "aws_route_table_association" "private" {
  for_each       = local.subnets
  subnet_id      = aws_subnet.private[each.key].id
  route_table_id = aws_route_table.private[each.key].id
}

output "topology" {
  value = {
    vpc_id = aws_vpc.this.id
    subnets = { for key, subnet in aws_subnet.private : key => {
      id   = subnet.id
      zone = subnet.availability_zone
      cidr = subnet.cidr_block
      tier = local.subnets[key].tier
    } }
  }
}

variable "private_layers" {
  type        = bool
  default     = false
  description = "Reserve app table routes for the private S3 gateway."
}

output "app_route_tables" {
  value = [for key, table in aws_route_table.private : table.id if local.subnets[key].tier == "app"]
}
