output "device_endpoint" {
  description = "Program this into terminal configuration. JT/T 808 on 7611, JT/T 1078 on 7800."
  value       = "${aws_eip.platform.public_ip}:7611"
}

output "media_endpoint" {
  value = "${aws_eip.platform.public_ip}:7800"
}

output "console_url" {
  value = "http://${aws_eip.platform.public_ip}:8081"
}

output "api_url" {
  value = "http://${aws_eip.platform.public_ip}:8080"
}

output "ssh" {
  value = var.ssh_public_key == "" ? "SSH disabled - use: aws ssm start-session --target ${aws_instance.platform.id}" : "ssh ec2-user@${aws_eip.platform.public_ip}"
}

output "blob_bucket" {
  value = aws_s3_bucket.blobs.bucket
}

output "postgres_dsn" {
  description = "Password is in state. Read with: terraform output -raw postgres_dsn"
  value       = var.enable_rds ? "postgres://jt:${random_password.db[0].result}@${aws_db_instance.main[0].endpoint}/jt?sslmode=require" : "rds disabled - postgres runs on the instance"
  sensitive   = true
}

output "ecr_repository" {
  description = "Push the image here. scripts/deploy-pilot.sh reads this."
  value       = aws_ecr_repository.platform.repository_url
}

output "instance_id" {
  description = "Target for SSM. scripts/deploy-pilot.sh reads this."
  value       = aws_instance.platform.id
}

output "region" {
  value = var.region
}

output "clickhouse_password" {
  description = "Read with: terraform output -raw clickhouse_password"
  value       = random_password.clickhouse.result
  sensitive   = true
}
