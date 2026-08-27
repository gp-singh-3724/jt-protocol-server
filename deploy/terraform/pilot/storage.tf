resource "random_id" "bucket" {
  byte_length = 4
}

resource "aws_s3_bucket" "blobs" {
  force_destroy = var.force_destroy_blobs

  bucket = "jt-${var.env}-blobs-${random_id.bucket.hex}"
}

resource "aws_s3_bucket_public_access_block" "blobs" {
  bucket = aws_s3_bucket.blobs.id

  block_public_acls       = true
  block_public_policy     = true
  ignore_public_acls      = true
  restrict_public_buckets = true
}

resource "aws_s3_bucket_server_side_encryption_configuration" "blobs" {
  bucket = aws_s3_bucket.blobs.id

  rule {
    apply_server_side_encryption_by_default {
      sse_algorithm = "AES256"
    }
  }
}

# Snapshots and active-safety attachments are the only objects here, and both
# are evidence. Expiry is a legal question wearing a storage costume — the
# default is a placeholder, not an answer.
resource "aws_s3_bucket_lifecycle_configuration" "blobs" {
  bucket = aws_s3_bucket.blobs.id

  rule {
    id     = "expire-evidence"
    status = "Enabled"

    filter {}

    expiration {
      days = var.snapshot_retention_days
    }

    abort_incomplete_multipart_upload {
      days_after_initiation = 3
    }
  }
}

resource "aws_db_subnet_group" "main" {
  count = var.enable_rds ? 1 : 0

  name       = "jt-${var.env}"
  subnet_ids = [aws_subnet.public.id, aws_subnet.public_b.id]
}

resource "random_password" "db" {
  count = var.enable_rds ? 1 : 0

  length  = 32
  special = false
}

resource "aws_db_instance" "main" {
  count = var.enable_rds ? 1 : 0

  identifier     = "jt-${var.env}"
  engine         = "postgres"
  engine_version = "16"
  instance_class = var.db_instance_class

  allocated_storage     = 20
  max_allocated_storage = 100
  storage_type          = "gp3"
  storage_encrypted     = true

  db_name  = "jt"
  username = "jt"
  password = random_password.db[0].result

  db_subnet_group_name   = aws_db_subnet_group.main[0].name
  vpc_security_group_ids = [aws_security_group.database.id]
  publicly_accessible    = false

  backup_retention_period = 7
  skip_final_snapshot     = true
  deletion_protection     = false

  # A pilot is where you find out the schema is wrong. Neither of these should
  # survive into anything carrying a customer's fleet.

  tags = { Name = "jt-${var.env}" }
}
