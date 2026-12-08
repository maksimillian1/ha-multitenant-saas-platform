variable "bucket_name" {
  type = string
}

variable "trusted_principal_arns" {
  type        = list(string)
  description = "Principals allowed to assume the backup role."
}

variable "noncurrent_wal_days" {
  type    = number
  default = 30
}

variable "force_destroy" {
  type    = bool
  default = false
}
