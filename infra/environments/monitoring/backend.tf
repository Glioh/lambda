terraform {
  backend "s3" {
    key          = "staging/monitoring.tfstate"
    region       = "us-east-2"
    encrypt      = true
    use_lockfile = true
  }
}
