module "harness" {
  source      = "../../modules/harness"
  environment = "staging"
}
output "harness_dashboard" { value = module.harness.dashboard }
