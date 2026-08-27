# State lives in S3, locked.
#
# A local state file is a single point of failure with two failure modes, and
# this configuration hits both: losing it orphans every resource — they keep
# running, keep billing, and Terraform can no longer see them — and it cannot
# be shared, so exactly one machine can manage the stack.
#
# Locking is S3-native (`use_lockfile`), which Terraform 1.10 added. The older
# arrangement needed a DynamoDB table alongside the bucket; this needs nothing
# but the bucket, and two applies racing each other now fail loudly instead of
# writing over one another.
#
# The bucket is created by ../bootstrap, which keeps local state because a
# backend cannot live in the state it is the backend for. Its name is
# deterministic — jt-tfstate-<account>-<region> — so this block can name it
# without anyone having to look it up. Change the account here if you deploy
# into a different one; a backend block cannot take variables.
terraform {
  backend "s3" {
    bucket       = "jt-tfstate-802777211368-ap-south-1"
    key          = "pilot/terraform.tfstate"
    region       = "ap-south-1"
    encrypt      = true
    use_lockfile = true
  }
}
