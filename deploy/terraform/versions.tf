terraform {
  required_version = ">= 1.6"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.0"
    }
  }

  # State is kept locally by default. For a team, keep it in S3 instead:
  # backend "s3" {
  #   bucket       = "your-terraform-state-bucket"
  #   key          = "opk-whatsapp-ai/terraform.tfstate"
  #   region       = "eu-west-1"
  #   use_lockfile = true
  # }
}

provider "aws" {
  region = var.region
  default_tags {
    tags = {
      Project = var.name
    }
  }
}
