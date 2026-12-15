locals {
  name = "lambda-staging-trial"
}

data "aws_vpc" "staging" {
  tags = { Name = "lambda-staging", Environment = "staging" }
}

data "aws_subnets" "database" {
  filter {
    name   = "vpc-id"
    values = [data.aws_vpc.staging.id]
  }
  tags = { Tier = "db" }
}

data "aws_security_group" "db" {
  name   = "lambda-staging-db"
  vpc_id = data.aws_vpc.staging.id
}

resource "aws_db_subnet_group" "trial" {
  name       = local.name
  subnet_ids = data.aws_subnets.database.ids
}

# Synthetic staging only. Production has a separate protected data lifecycle.
resource "aws_db_instance" "trial" {
  identifier                  = local.name
  db_name                     = "lambda"
  engine                      = "postgres"
  engine_version              = "17.12"
  instance_class              = "db.t4g.micro"
  username                    = "lambda_admin"
  manage_master_user_password = true
  storage_encrypted           = true
  allocated_storage           = 20
  storage_type                = "gp3"
  db_subnet_group_name        = aws_db_subnet_group.trial.name
  vpc_security_group_ids      = [data.aws_security_group.db.id]
  publicly_accessible         = false
  backup_retention_period     = 1
  skip_final_snapshot         = true
  delete_automated_backups    = true
  copy_tags_to_snapshot       = true
}
