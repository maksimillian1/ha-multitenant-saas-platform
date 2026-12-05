terraform {
  required_version = ">= 1.9"
  required_providers {
    aws = {
      source  = "hashicorp/aws"
      version = "~> 6.75"
    }
  }
}

variable "emulator_dir" {
  type        = string
  description = "The emulator's files for this run: ~/.aws/emulator/<port>."
}

variable "emulator_endpoint" {
  type    = string
  default = "https://aws-emulator.test:9297"
}

provider "aws" {
  region              = "eu-central-1"
  allowed_account_ids = ["000000000000"]

  shared_credentials_files = ["${var.emulator_dir}/emulator_credentials"]
  shared_config_files      = ["${var.emulator_dir}/config"]
  profile                  = "default"
  insecure                 = true
  s3_use_path_style        = true

  endpoints {
    iam       = var.emulator_endpoint
    kms       = var.emulator_endpoint
    s3        = var.emulator_endpoint
    s3control = var.emulator_endpoint
    sts       = var.emulator_endpoint
  }
}

data "aws_caller_identity" "current" {}

module "backup_storage" {
  source                 = "../modules/backup-storage"
  bucket_name            = "infra-test-backup"
  trusted_principal_arns = ["arn:aws:iam::${data.aws_caller_identity.current.account_id}:root"]
  force_destroy          = true
}

output "bucket_name" {
  value = module.backup_storage.bucket_name
}

output "kms_key_arn" {
  value = module.backup_storage.kms_key_arn
}

output "writer_role_arn" {
  value = module.backup_storage.writer_role_arn
}
