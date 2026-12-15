resource "aws_vpc_endpoint" "layers" {
  vpc_id          = module.network.topology.vpc_id
  service_name    = "com.amazonaws.us-east-2.s3"
  route_table_ids = module.network.app_route_tables
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = "*"
      Action    = "s3:GetObject"
      Resource  = "arn:aws:s3:::prod-us-east-2-starport-layer-bucket/*"
    }]
  })
}
resource "aws_vpc_security_group_egress_rule" "layers" {
  for_each          = toset(["host", "web", "worker", "migrate"])
  security_group_id = aws_security_group.tier[each.key].id
  prefix_list_id    = aws_vpc_endpoint.layers.prefix_list_id
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}
