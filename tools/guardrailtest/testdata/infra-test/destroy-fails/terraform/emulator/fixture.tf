resource "terraform_data" "fixture" {
  lifecycle {
    prevent_destroy = true
  }
}
