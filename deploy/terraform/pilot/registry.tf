# The image the instance runs.
#
# A registry rather than building on the box: the instance is a t4g.large and
# compiling the platform on it competes with the fleet it is carrying. Pushing
# a built image also means the thing that was tested is the thing that runs.
resource "aws_ecr_repository" "platform" {
  name                 = "jt-${var.env}"
  image_tag_mutability = "MUTABLE"

  image_scanning_configuration {
    scan_on_push = true
  }

  # A pilot's images are disposable and the repository should be too. This is
  # false in anything carrying real evidence.
  force_delete = true

  tags = { Name = "jt-${var.env}" }
}

# Keep the last ten images. Untagged layers from a rebuilt tag accumulate
# otherwise, and nobody notices until the bill does.
resource "aws_ecr_lifecycle_policy" "platform" {
  repository = aws_ecr_repository.platform.name

  policy = jsonencode({
    rules = [{
      rulePriority = 1
      description  = "Keep the last 10 images"
      selection = {
        tagStatus   = "any"
        countType   = "imageCountMoreThan"
        countNumber = 10
      }
      action = { type = "expire" }
    }]
  })
}

# Pull-only. The instance runs images; it does not publish them, and a
# compromised instance must not be able to replace what the fleet runs.
resource "aws_iam_role_policy" "ecr_pull" {
  name = "jt-${var.env}-ecr-pull"
  role = aws_iam_role.instance.id

  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [
      {
        Effect   = "Allow"
        Action   = ["ecr:GetAuthorizationToken"]
        Resource = "*"
      },
      {
        Effect = "Allow"
        Action = [
          "ecr:BatchGetImage",
          "ecr:GetDownloadUrlForLayer",
          "ecr:BatchCheckLayerAvailability",
        ]
        Resource = aws_ecr_repository.platform.arn
      },
    ]
  })
}
