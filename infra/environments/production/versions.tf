terraform {
  required_version = "~> 1.17.0"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }
}

variable "account_id" {
  type        = string
  description = "Expected production account ID, supplied independently of the active credentials."
  nullable    = false
  validation {
    condition     = can(regex("^[0-9]{12}$", var.account_id))
    error_message = "Provide the 12-digit production AWS account ID."
  }
}

provider "aws" {
  region              = "us-east-2"
  allowed_account_ids = [var.account_id]

  default_tags {
    tags = {
      Project     = "lambda"
      Environment = "production"
      ManagedBy   = "terraform"
    }
  }
}
