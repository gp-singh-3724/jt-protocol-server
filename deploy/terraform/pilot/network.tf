data "aws_availability_zones" "available" {
  state = "available"
}

# One AZ. A pilot that loses its box loses its box; multi-AZ buys nothing until
# there is more than one gateway to fail between.
resource "aws_vpc" "main" {
  cidr_block           = "10.20.0.0/16"
  enable_dns_hostnames = true
  enable_dns_support   = true

  tags = { Name = "jt-${var.env}" }
}

resource "aws_internet_gateway" "main" {
  vpc_id = aws_vpc.main.id
  tags   = { Name = "jt-${var.env}" }
}

resource "aws_subnet" "public" {
  vpc_id                  = aws_vpc.main.id
  cidr_block              = "10.20.1.0/24"
  availability_zone       = data.aws_availability_zones.available.names[0]
  map_public_ip_on_launch = true

  tags = { Name = "jt-${var.env}-public-a" }
}

# RDS demands two AZs even for a single-AZ instance.
resource "aws_subnet" "public_b" {
  vpc_id            = aws_vpc.main.id
  cidr_block        = "10.20.2.0/24"
  availability_zone = data.aws_availability_zones.available.names[1]

  tags = { Name = "jt-${var.env}-public-b" }
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.main.id

  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.main.id
  }

  tags = { Name = "jt-${var.env}-public" }
}

resource "aws_route_table_association" "public" {
  subnet_id      = aws_subnet.public.id
  route_table_id = aws_route_table.public.id
}

resource "aws_route_table_association" "public_b" {
  subnet_id      = aws_subnet.public_b.id
  route_table_id = aws_route_table.public.id
}

# Device-facing. Terminals dial in from cellular NAT pools whose addresses are
# neither known nor stable, so these two ports cannot be range-restricted. The
# gateway's provisioning whitelist is what actually rejects strangers — an
# unregistered terminal gets a 0x8100 registration failure, not a socket.
resource "aws_security_group" "devices" {
  name        = "jt-${var.env}-devices"
  description = "JT/T 808 and 1078 terminal traffic"
  vpc_id      = aws_vpc.main.id

  ingress {
    description = "JT/T 808 session"
    from_port   = 7611
    to_port     = 7611
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  ingress {
    description = "JT/T 1078 media ingest"
    from_port   = 7800
    to_port     = 7800
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  # Active-safety evidence. A terminal opens this after 0x9208, from the same
  # anywhere its control connection comes from.
  ingress {
    description = "T/JSATL12 attachment upload"
    from_port   = 7900
    to_port     = 7900
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  # 0x9206 file upload: the control connection and the passive data range the
  # server advertises. Without the range a transfer negotiates and then hangs,
  # which looks like a device fault rather than a firewall.
  ingress {
    description = "FTP control"
    from_port   = 2121
    to_port     = 2121
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  ingress {
    description = "FTP passive data"
    from_port   = 30000
    to_port     = 30019
    protocol    = "tcp"
    cidr_blocks = ["0.0.0.0/0"]
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = { Name = "jt-${var.env}-devices" }
}

# Operator-facing. The API and console ship without authentication by design —
# docs/04-operations/security.md says both expect an identity-aware proxy in
# front. Until one exists, this security group is the only thing between the
# fleet's live video and the internet. Keep admin_cidrs narrow.
resource "aws_security_group" "operator" {
  name        = "jt-${var.env}-operator"
  description = "API, console, WHEP and SSH - restricted sources only"
  vpc_id      = aws_vpc.main.id

  ingress {
    description = "REST API and SSE stream"
    from_port   = 8080
    to_port     = 8080
    protocol    = "tcp"
    cidr_blocks = var.admin_cidrs
  }

  ingress {
    description = "Operator console"
    from_port   = 8081
    to_port     = 8081
    protocol    = "tcp"
    cidr_blocks = var.admin_cidrs
  }

  ingress {
    description = "WHEP signalling"
    from_port   = 8090
    to_port     = 8090
    protocol    = "tcp"
    cidr_blocks = var.admin_cidrs
  }

  # WebRTC media leaves over ephemeral UDP once WHEP has negotiated. Without
  # this the console shows a connected session and no picture.
  ingress {
    description = "WebRTC ICE/RTP"
    from_port   = 32768
    to_port     = 60999
    protocol    = "udp"
    cidr_blocks = var.admin_cidrs
  }

  dynamic "ingress" {
    for_each = var.ssh_public_key == "" ? [] : [1]
    content {
      description = "SSH"
      from_port   = 22
      to_port     = 22
      protocol    = "tcp"
      cidr_blocks = var.admin_cidrs
    }
  }

  egress {
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }

  tags = { Name = "jt-${var.env}-operator" }
}

resource "aws_security_group" "database" {
  name        = "jt-${var.env}-database"
  description = "Postgres, reachable only from the platform instance"
  vpc_id      = aws_vpc.main.id

  ingress {
    description     = "Postgres"
    from_port       = 5432
    to_port         = 5432
    protocol        = "tcp"
    security_groups = [aws_security_group.devices.id]
  }

  tags = { Name = "jt-${var.env}-database" }
}
