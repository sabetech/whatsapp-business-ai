# Container registry, message queue, duplicate-check table, secrets and logs.

resource "aws_ecr_repository" "main" {
  name                 = var.name
  image_tag_mutability = "MUTABLE"
  image_scanning_configuration {
    scan_on_push = true
  }
}

resource "aws_ecr_lifecycle_policy" "main" {
  repository = aws_ecr_repository.main.name
  policy = jsonencode({
    rules = [{
      rulePriority = 1
      description  = "Keep the 20 most recent images"
      selection = {
        tagStatus   = "any"
        countType   = "imageCountMoreThan"
        countNumber = 20
      }
      action = { type = "expire" }
    }]
  })
}

# A message that fails 5 times moves to the dead-letter queue instead of
# being retried forever.
resource "aws_sqs_queue" "dead_letter" {
  name                      = "${var.name}-messages-dlq"
  message_retention_seconds = 1209600 # 14 days
  sqs_managed_sse_enabled   = true
}

resource "aws_sqs_queue" "messages" {
  name = "${var.name}-messages"
  # Longer than the 4-minute claim on a message (3-minute reply timeout + 1).
  visibility_timeout_seconds = 300
  message_retention_seconds  = 86400 # a day: older questions are stale
  receive_wait_time_seconds  = 20
  sqs_managed_sse_enabled    = true
  redrive_policy = jsonencode({
    deadLetterTargetArn = aws_sqs_queue.dead_letter.arn
    maxReceiveCount     = 5
  })
}

resource "aws_dynamodb_table" "dedupe" {
  name         = "${var.name}-dedupe"
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = "id"

  attribute {
    name = "id"
    type = "S"
  }
  ttl {
    attribute_name = "expires_at"
    enabled        = true
  }
  server_side_encryption {
    enabled = true
  }
}

# One secret holding every secret value as JSON keys (see secret_keys).
# Terraform creates it empty; put the values in yourself (README), so they
# never pass through Terraform or its state.
resource "aws_secretsmanager_secret" "app" {
  name                    = "${var.name}/app"
  description             = "Secrets for ${var.name}: one JSON key per environment variable."
  recovery_window_in_days = 7
}

resource "aws_cloudwatch_log_group" "service" {
  name              = "/ecs/${var.name}"
  retention_in_days = var.log_retention_days
}
