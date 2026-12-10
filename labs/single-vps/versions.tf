terraform {
  required_version = ">= 1.6"

  # The community provider for the Contabo-compatible API. Pinned because the
  # generated client's behaviour is part of what the lab exercises.
  required_providers {
    contabo = {
      source  = "hayone1/contabo"
      version = "0.3.4"
    }
    tls = {
      source  = "hashicorp/tls"
      version = "~> 4.0"
    }
  }
}
