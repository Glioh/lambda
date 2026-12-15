module "network" {
  source = "../../modules/network"
  name   = "lambda-staging"
  cidr   = "10.42.0.0/16"
  zones  = ["us-east-2a", "us-east-2b"]
}

resource "aws_ecs_cluster" "staging" {
  name = "lambda-staging"
  setting {
    name  = "containerInsights"
    value = "enabled"
  }
}

resource "aws_ecr_repository" "images" {
  for_each             = toset(["web", "api", "worker", "migrate"])
  name                 = "lambda-staging/${each.key}"
  image_tag_mutability = "IMMUTABLE"
  force_delete         = false

  image_scanning_configuration {
    scan_on_push = true
  }
}

output "network" {
  value = module.network.topology
}

output "cluster_name" {
  value = aws_ecs_cluster.staging.name
}

output "repositories" {
  value = { for key, repo in aws_ecr_repository.images : key => repo.repository_url }
}
