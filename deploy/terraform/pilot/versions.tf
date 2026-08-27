terraform {
  required_version = ">= 1.9"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 5.60"
    }
    random = {
      source  = "hashicorp/random"
      version = "~> 3.6"
    }
  }

  # State is local until there is a second operator. Moving to S3 + DynamoDB
  # locking is a backend block and `terraform init -migrate-state`, not a
  # rewrite — do it before anyone else runs apply.
}

provider "aws" {
  region = var.region

  default_tags {
    tags = {
      Project   = "jt-protocol-server"
      Env       = var.env
      ManagedBy = "terraform"
    }
  }
}
