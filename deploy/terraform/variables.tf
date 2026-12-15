variable "name" {
  description = "Name prefix for every resource."
  type        = string
  default     = "opk-whatsapp-ai"
}

variable "region" {
  description = "AWS region."
  type        = string
  default     = "eu-west-1"
}

variable "domain_name" {
  description = "Public hostname for the service, e.g. assistant.example.com. Meta's webhook URL becomes https://<domain_name>/webhook/whatsapp."
  type        = string
}

variable "image_tag" {
  description = "Tag of the image in the ECR repository to run."
  type        = string
  default     = "latest"
}

variable "orgs_file" {
  description = "Path to the organizations file (no secrets in it). Its contents are passed to the service as ORGS_JSON."
  type        = string
  default     = "../../orgs.json"
}

variable "secret_keys" {
  description = "Environment variables read from the Secrets Manager secret: the shared ones plus every *_env name in the organizations file. Each must exist as a key in the secret's JSON before the service starts."
  type        = list(string)
  default = [
    "OPENROUTER_API_KEY",
    "WHATSAPP_APP_SECRET",
    "WHATSAPP_VERIFY_TOKEN",
  ]
}

variable "openrouter_model" {
  description = "OpenRouter model id."
  type        = string
}

variable "environment" {
  description = "Other plain (non-secret) environment variables, e.g. AGENT_LOG_LEVEL."
  type        = map(string)
  default     = {}
}

variable "desired_count" {
  description = "Number of running copies. More than one is safe: SQS and DynamoDB make sure each message is answered once."
  type        = number
  default     = 1
}

variable "workers" {
  description = "Messages each copy answers at once. Answering is mostly waiting on the model and databases, so this can exceed the CPU count."
  type        = number
  default     = 8
}

variable "workers_per_org" {
  description = "How many of those workers one organization may use at once, so a slow organization cannot hold them all. 0 = half of workers (all of them with a single organization)."
  type        = number
  default     = 0
}

variable "cpu" {
  description = "Fargate CPU units per copy."
  type        = number
  default     = 256
}

variable "memory" {
  description = "Fargate memory (MiB) per copy."
  type        = number
  default     = 512
}

variable "log_retention_days" {
  description = "How long CloudWatch keeps the service's logs."
  type        = number
  default     = 30
}

variable "alarm_email" {
  description = "Optional address to email when messages fail repeatedly (land in the dead-letter queue) or the service is unhealthy. Empty disables alarms."
  type        = string
  default     = ""
}
