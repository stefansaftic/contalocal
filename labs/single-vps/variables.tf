variable "api_url" {
  description = "Base URL of the ContaLocal API (the emulator)."
  type        = string
  default     = "http://127.0.0.1:4580"
}

variable "oauth2_token_url" {
  description = "Token endpoint. The emulator accepts any credentials."
  type        = string
  default     = "http://127.0.0.1:4580/auth/realms/contalocal/protocol/openid-connect/token"
}

variable "oauth2_client_id" {
  description = "OAuth2 client id."
  type        = string
  default     = "local"
}

variable "oauth2_client_secret" {
  description = "OAuth2 client secret. Unused by the emulator unless strict auth is enabled."
  type        = string
  default     = "local"
  sensitive   = true
}

variable "oauth2_user" {
  description = "API user name."
  type        = string
  default     = "owner@example.com"
}

variable "oauth2_pass" {
  description = "API user password."
  type        = string
  default     = "lab"
  sensitive   = true
}

variable "region" {
  description = "Region slug."
  type        = string
  default     = "EU"
}

variable "product_id" {
  description = "Product for the guest. The default is the smallest current VPS plan."
  type        = string
  default     = "V153"
}

variable "image_id" {
  description = "Standard image id. Defaults to Ubuntu 24.04."
  type        = string
  default     = "d64d5c6c-9dda-4e38-8174-0ee282474d8a"
}

variable "tls_groups" {
  description = "OpenSSL groups for TLS 1.3, in preference order. P-384 first is the NSA CNSA baseline; the hybrid X25519MLKEM768 group requires OpenSSL 3.5 (Ubuntu 26.04) and is the post-quantum option."
  type        = string
  default     = "P-384:X25519"
}

variable "edge_port" {
  description = "Port the emulator's edge proxy listens on (CONTA_LOCAL_EDGE_ADDR), used only for the site URL."
  type        = number
  default     = 8080
}
