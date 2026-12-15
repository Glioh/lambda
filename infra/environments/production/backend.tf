terraform {
  backend "s3" {
    key          = "production/platform.tfstate"
    region       = "us-east-2"
    encrypt      = true
    use_lockfile = true
  }
}
