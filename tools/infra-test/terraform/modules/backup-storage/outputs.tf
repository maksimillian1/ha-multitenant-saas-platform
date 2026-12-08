output "bucket_name" {
  value = aws_s3_bucket.backup.id
}

output "kms_key_arn" {
  value = aws_kms_key.backup.arn
}

output "writer_role_arn" {
  value = aws_iam_role.backup.arn
}
