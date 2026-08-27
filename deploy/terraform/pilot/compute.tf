data "aws_ami" "al2023_arm" {
  most_recent = true
  owners      = ["amazon"]

  filter {
    name   = "name"
    values = ["al2023-ami-2023.*-kernel-6.*-arm64"]
  }
}

resource "aws_key_pair" "admin" {
  count = var.ssh_public_key == "" ? 0 : 1

  key_name   = "jt-${var.env}"
  public_key = var.ssh_public_key
}

resource "aws_iam_role" "instance" {
  name = "jt-${var.env}-instance"

  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Principal = { Service = "ec2.amazonaws.com" }
      Action    = "sts:AssumeRole"
    }]
  })
}

# Console access without opening SSH, and the only way in when ssh_public_key
# is empty.
resource "aws_iam_role_policy_attachment" "ssm" {
  role       = aws_iam_role.instance.name
  policy_arn = "arn:aws:iam::aws:policy/AmazonSSMManagedInstanceCore"
}

resource "aws_iam_role_policy" "blobs" {
  name = "jt-${var.env}-blobs"
  role = aws_iam_role.instance.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Action = [
        "s3:GetObject",
        "s3:PutObject",
        "s3:DeleteObject",
        "s3:ListBucket",
      ]
      Resource = [
        aws_s3_bucket.blobs.arn,
        "${aws_s3_bucket.blobs.arn}/*",
      ]
    }]
  })
}

resource "aws_iam_instance_profile" "instance" {
  name = "jt-${var.env}-instance"
  role = aws_iam_role.instance.name
}

resource "aws_instance" "platform" {
  ami                    = data.aws_ami.al2023_arm.id
  instance_type          = var.instance_type
  subnet_id              = aws_subnet.public.id
  vpc_security_group_ids = [aws_security_group.devices.id, aws_security_group.operator.id]
  iam_instance_profile   = aws_iam_instance_profile.instance.name
  key_name               = var.ssh_public_key == "" ? null : aws_key_pair.admin[0].key_name

  root_block_device {
    volume_type           = "gp3"
    volume_size           = var.root_volume_gb
    encrypted             = true
    delete_on_termination = true
  }

  metadata_options {
    http_tokens   = "required"
    http_endpoint = "enabled"
  }

  user_data = <<-EOF
    #!/bin/bash
    set -euxo pipefail

    dnf update -y
    dnf install -y docker git
    systemctl enable --now docker
    usermod -aG docker ec2-user

    mkdir -p /usr/local/lib/docker/cli-plugins
    curl -fsSL \
      https://github.com/docker/compose/releases/latest/download/docker-compose-linux-aarch64 \
      -o /usr/local/lib/docker/cli-plugins/docker-compose
    chmod +x /usr/local/lib/docker/cli-plugins/docker-compose

    # The gateway takes a connection ramp on every platform restart: 1,000
    # terminals reconnecting at once. The default backlog silently drops the
    # tail while every application counter still reads healthy.
    echo 'net.core.somaxconn = 4096' > /etc/sysctl.d/99-jt.conf
    echo 'net.ipv4.tcp_max_syn_backlog = 8192' >> /etc/sysctl.d/99-jt.conf
    sysctl --system

    mkdir -p /opt/jt/var
    chown -R ec2-user:ec2-user /opt/jt
  EOF

  user_data_replace_on_change = false

  tags = { Name = "jt-${var.env}-platform" }
}

# Terminals are provisioned with the platform address baked into their config.
# If this address changes, every deployed device must be reconfigured over SMS
# or by hand. Never let it be ephemeral.
resource "aws_eip" "platform" {
  instance = aws_instance.platform.id
  domain   = "vpc"

  tags = { Name = "jt-${var.env}-platform" }
}
