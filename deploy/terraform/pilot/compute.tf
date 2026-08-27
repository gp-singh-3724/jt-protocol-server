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

locals {
  # The compose file rendered with PLACEHOLDERS where the secrets go.
  #
  # This string ends up in user-data, and user-data is readable by anything
  # holding ec2:DescribeInstanceAttribute — a permission the AWS-managed
  # ReadOnlyAccess policy grants. Interpolating the database master password
  # here put it one read-only API call from anyone in the account, with no SSH
  # and no Terraform state required.
  #
  # The instance fetches the real values from Parameter Store at boot and
  # substitutes them into the file on disk. See secrets.tf.
  compose_file = templatefile("${path.module}/../../compose/docker-compose.pilot.yml.tftpl", {
    image        = "${aws_ecr_repository.platform.repository_url}:latest"
    region       = var.region
    ch_password  = "$${JT_CH_PASSWORD}"
    bucket       = aws_s3_bucket.blobs.bucket
    postgres_dsn = "$${JT_POSTGRES_DSN}"
    # The FTP data channel advertises an address the terminal must reach, and
    # behind NAT that is the elastic IP rather than anything the container can
    # see. A wrong value here fails only on upload, long after everything else
    # looks healthy.
    public_ip = aws_eip.platform.public_ip
  })
}

resource "random_password" "clickhouse" {
  length  = 32
  special = false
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

  user_data = templatefile("${path.module}/user-data.sh.tftpl", {
    region       = var.region
    env          = var.env
    registry     = aws_ecr_repository.platform.repository_url
    compose      = local.compose_file
    ecr_registry = split("/", aws_ecr_repository.platform.repository_url)[0]
  })

  user_data_replace_on_change = false

  # The instance reads these at boot, and nothing in user-data references the
  # resources — user-data names the parameters by path, so Terraform sees no
  # edge and is free to build the instance first. It did: the postgres DSN
  # depends on RDS and lands minutes later, so the instance booted, called
  # GetParameter, and cloud-init failed with ParameterNotFound.
  depends_on = [
    aws_ssm_parameter.postgres_dsn,
    aws_ssm_parameter.clickhouse_password,
  ]

  tags = { Name = "jt-${var.env}-platform" }
}

# Terminals are provisioned with the platform address baked into their config.
# If this address changes, every deployed device must be reconfigured over SMS
# or by hand. Never let it be ephemeral.
#
# Allocated independently of the instance and associated afterwards. Attaching
# it directly would be simpler and would also be a dependency cycle: the
# instance's user-data renders a compose file that has to name this address,
# so the address must exist first.
resource "aws_eip" "platform" {
  domain = "vpc"

  tags = { Name = "jt-${var.env}-platform" }
}

resource "aws_eip_association" "platform" {
  instance_id   = aws_instance.platform.id
  allocation_id = aws_eip.platform.id
}
