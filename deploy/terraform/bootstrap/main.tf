# The bucket that holds every other configuration's state.
#
# Separate from the pilot, and applied first, because of the obvious
# chicken-and-egg: a backend cannot live in the state it is the backend for.
# This one configuration keeps local state, which is acceptable precisely
# because it holds nothing that matters — one bucket, no secrets, and it is
# reconstructible with `terraform import` in a minute if it is ever lost.
#
# Apply it once per account:
#
#     cd deploy/terraform/bootstrap
#     terraform init && terraform apply
#
# Then `terraform init -migrate-state` in any configuration that wants it.

terraform {
  required_version = ">= 1.10"

  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }
}

provider "aws" {
  region = var.region
}

variable "region" {
  description = "State lives in the same region as what it describes, so a regional outage does not separate them."
  type        = string
  default     = "ap-south-1"
}

data "aws_caller_identity" "current" {}

locals {
  # Deterministic rather than random, so a backend block can name it without
  # anybody having to look it up. Bucket names are globally unique, and the
  # account id is what makes this one so.
  bucket = "jt-tfstate-${data.aws_caller_identity.current.account_id}-${var.region}"
}

resource "aws_s3_bucket" "state" {
  bucket = local.bucket

  # No force_destroy, deliberately. State is the only record of what exists;
  # a bucket that refuses to vanish under a stray destroy is the point.
  tags = { Name = "jt-terraform-state" }
}

# Versioning is not optional for state. A corrupt or truncated write is
# recoverable only if the previous object is still there, and "terraform state
# push went wrong" is the situation this exists for.
resource "aws_s3_bucket_versioning" "state" {
  bucket = aws_s3_bucket.state.id

  versioning_configuration {
    status = "Enabled"
  }
}

# State holds database passwords in cleartext. Encrypting at rest does not make
# that acceptable — it makes it survivable.
resource "aws_s3_bucket_server_side_encryption_configuration" "state" {
  bucket = aws_s3_bucket.state.id

  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
  # Terraform reads state on every plan, and a bucket key cuts the KMS request
  # cost of that when a customer-managed key is used instead of AES256.
  rule {
    bucket_key_enabled = true
  }
}

resource "aws_s3_bucket_public_access_block" "state" {
  bucket = aws_s3_bucket.state.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

# Old versions accumulate: every apply writes a new object. Ninety days is long
# enough to recover from a mistake nobody noticed for a month, and short enough
# that the bucket does not grow without limit.
resource "aws_s3_bucket_lifecycle_configuration" "state" {
  bucket = aws_s3_bucket.state.id

  rule {
    id     = "expire-old-state-versions"
    status = "Enabled"

    filter {}

    noncurrent_version_expiration {
      noncurrent_days = 90
    }

    abort_incomplete_multipart_upload {
      days_after_initiation = 7
    }
  }
}

# Refuse any request that is not TLS. State moves database passwords over this.
resource "aws_s3_bucket_policy" "state" {
  bucket = aws_s3_bucket.state.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Sid       = "DenyInsecureTransport"
      Effect    = "Deny"
      Principal = "*"
      Action    = "s3:*"
      Resource = [
        aws_s3_bucket.state.arn,
        "${aws_s3_bucket.state.arn}/*",
      ]
      Condition = {
        Bool = { "aws:SecureTransport" = "false" }
      }
    }]
  })

  depends_on = [aws_s3_bucket_public_access_block.state]
}

output "bucket" {
  description = "Name this in a backend block."
  value       = aws_s3_bucket.state.id
}

output "backend_block" {
  description = "Paste-ready backend configuration."
  value       = <<-EOT
    terraform {
      backend "s3" {
        bucket       = "${aws_s3_bucket.state.id}"
        key          = "<config-name>/terraform.tfstate"
        region       = "${var.region}"
        encrypt      = true
        use_lockfile = true
      }
    }
  EOT
}
