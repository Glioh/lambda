variable "restore" {
  type        = bool
  default     = false
  description = "Snapshot the migrated synthetic database and restore an isolated copy."
}

resource "aws_db_snapshot" "drill" {
  count                  = var.restore ? 1 : 0
  db_instance_identifier = aws_db_instance.trial.identifier
  db_snapshot_identifier = "${local.name}-drill"
}

resource "aws_db_instance" "restore" {
  count                    = var.restore ? 1 : 0
  identifier               = "${local.name}-restore"
  storage_encrypted        = true
  snapshot_identifier      = aws_db_snapshot.drill[0].id
  instance_class           = "db.t4g.micro"
  db_subnet_group_name     = aws_db_subnet_group.trial.name
  vpc_security_group_ids   = [data.aws_security_group.db.id]
  publicly_accessible      = false
  backup_retention_period  = 0
  skip_final_snapshot      = true
  delete_automated_backups = true
}

# The snapshot carries the password at snapshot time. Never rotate mid-drill.
resource "aws_ecs_task_definition" "restore" {
  count                    = var.restore ? 1 : 0
  family                   = "${local.name}-restore"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = "256"
  memory                   = "512"
  execution_role_arn       = aws_ecs_task_definition.task["migrate"].execution_role_arn
  container_definitions    = replace(aws_ecs_task_definition.task["migrate"].container_definitions, aws_db_instance.trial.endpoint, aws_db_instance.restore[0].endpoint)
}

output "restore_task" {
  value = one(aws_ecs_task_definition.restore[*].arn)
}
