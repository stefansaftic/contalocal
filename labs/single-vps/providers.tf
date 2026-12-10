provider "contabo" {
  api                  = var.api_url
  oauth2_token_url     = var.oauth2_token_url
  oauth2_client_id     = var.oauth2_client_id
  oauth2_client_secret = var.oauth2_client_secret
  oauth2_user          = var.oauth2_user
  oauth2_pass          = var.oauth2_pass
}
