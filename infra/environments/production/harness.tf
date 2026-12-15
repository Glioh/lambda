module "harness" {
  source      = "../../modules/harness"
  environment = "production"
}
output "harness_dashboard" { value = module.harness.dashboard }
