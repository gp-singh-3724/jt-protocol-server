# Secrets the instance needs, held where they can be read by exactly one
# principal and audited when they are.
#
# They were previously interpolated into the rendered compose file, which is
# passed as user-data — and user-data is readable by anything with
# ec2:DescribeInstanceAttribute, a permission the AWS-managed ReadOnlyAccess
# policy grants. That put the database master password one read-only API call
# from anyone in the account.
#
# SecureString, so the value is encrypted at rest and every read is a CloudTrail
# event with a principal attached.

resource "aws_ssm_parameter" "postgres_dsn" {
  name  = "/jt/${var.env}/postgres_dsn"
  type  = "SecureString"
  value = var.enable_rds ? "postgres://jt:${random_password.db[0].result}@${aws_db_instance.main[0].endpoint}/jt?sslmode=require" : "postgres://jt:jt@postgres:5432/jt?sslmode=disable"

  tags = { Name = "jt-${var.env}-postgres-dsn" }
}

resource "aws_ssm_parameter" "clickhouse_password" {
  name  = "/jt/${var.env}/clickhouse_password"
  type  = "SecureString"
  value = random_password.clickhouse.result

  tags = { Name = "jt-${var.env}-clickhouse-password" }
}

# Read-only, and scoped to this environment's parameters rather than to the
# account's. An instance that is compromised should not be able to read another
# environment's database.
resource "aws_iam_role_policy" "secrets" {
  name = "jt-${var.env}-secrets"
  role = aws_iam_role.instance.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Action = [
        "ssm:GetParameter",
        "ssm:GetParameters",
      ]
      Resource = [
        aws_ssm_parameter.postgres_dsn.arn,
        aws_ssm_parameter.clickhouse_password.arn,
      ]
    }]
  })
}
