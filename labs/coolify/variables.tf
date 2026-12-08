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
  description = "Region slug for both guests."
  type        = string
  default     = "EU"
}

variable "product_id" {
  description = "Product for both guests. The default is the smallest current VPS plan."
  type        = string
  default     = "V153"
}

variable "image_id" {
  description = "Standard image id. Defaults to Ubuntu 24.04, the image the Coolify installer targets."
  type        = string
  default     = "d64d5c6c-9dda-4e38-8174-0ee282474d8a"
}

variable "root_password" {
  description = "Root password stored as an API secret and used for both guests. Lab only. The API enforces its password policy (upper/lower case, and either one digit with two special characters or three digits with one special character)."
  type        = string
  default     = "Coolify-Lab1!!"
  sensitive   = true
}

variable "db_password" {
  description = "Password for the PostgreSQL superuser used by Coolify. Lab only."
  type        = string
  default     = "CoolifyLab-Db1!!"
  sensitive   = true
}

variable "edge_port" {
  description = "Port the emulator's edge proxy listens on (CONTA_LOCAL_EDGE_ADDR), used only for the dashboard URL."
  type        = number
  default     = 8080
}
