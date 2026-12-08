resource "aws_iam_role_policy" "fixture" {
  role = aws_iam_role.backup.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = ["s3:DeleteObject", "s3:DeleteObjectVersion"]
      Resource = "${aws_s3_bucket.backup.arn}/*"
    }]
  })
}
