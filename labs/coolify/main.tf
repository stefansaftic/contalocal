# A two-guest Coolify lab on ContaLocal.
#
# vmd1 runs Coolify (Docker, Traefik, the dashboard) and vmd2 runs PostgreSQL.
# Both join an emulated private network, and an enforced firewall keeps the
# public surface to SSH, HTTP/HTTPS and Coolify's ports.

locals {
  net = "coolify-lab"
}

# The API takes root passwords and SSH keys as secret ids, the same way the
# real provider does.
resource "contabo_secret" "root_password" {
  name  = "coolify-lab-root"
  type  = "password"
  value = var.root_password
}

resource "contabo_instance" "coolify" {
  display_name  = "coolify"
  image_id      = var.image_id
  product_id    = var.product_id
  region        = var.region
  period        = 1
  default_user  = "root"
  root_password = contabo_secret.root_password.id

  user_data = templatefile("${path.module}/cloud-init/coolify.yaml.tftpl", {
    db_password = var.db_password
  })
}

resource "contabo_instance" "postgres" {
  display_name  = "postgres"
  image_id      = var.image_id
  product_id    = var.product_id
  region        = var.region
  period        = 1
  default_user  = "root"
  root_password = contabo_secret.root_password.id

  user_data = templatefile("${path.module}/cloud-init/postgres.yaml.tftpl", {
    db_password = var.db_password
  })
}

# Membership is assigned after creation, exactly like the real API. The guests
# get deterministic addresses inside 198.19.0.0/16 and can reach each other
# over the private network only.
resource "contabo_private_network" "lab" {
  name         = local.net
  description  = "Coolify <-> PostgreSQL"
  region       = var.region
  instance_ids = [contabo_instance.coolify.id, contabo_instance.postgres.id]
}

# Firewall rules are enforced inside the guests. The emulator appends its own
# terminal "block all" rule, so only what is listed here is reachable.
resource "contabo_firewall" "lab" {
  name   = "coolify-lab"
  status = "active"

  instance_ids = [contabo_instance.coolify.id, contabo_instance.postgres.id]

  rules {
    inbound {
      display_name = "SSH"
      protocol     = "tcp"
      dest_ports   = ["22"]
      action       = "accept"
      status       = "active"
      src_cidr {
        ipv4 = ["0.0.0.0/0"]
        ipv6 = ["::/0"]
      }
    }

    inbound {
      display_name = "HTTP and HTTPS"
      protocol     = "tcp"
      dest_ports   = ["80", "443"]
      action       = "accept"
      status       = "active"
      src_cidr {
        ipv4 = ["0.0.0.0/0"]
        ipv6 = ["::/0"]
      }
    }

    inbound {
      display_name = "Coolify dashboard, realtime and terminal"
      protocol     = "tcp"
      dest_ports   = ["8000", "6001", "6002"]
      action       = "accept"
      status       = "active"
      src_cidr {
        ipv4 = ["0.0.0.0/0"]
        ipv6 = ["::/0"]
      }
    }

    inbound {
      display_name = "PostgreSQL from the private network"
      protocol     = "tcp"
      dest_ports   = ["5432"]
      action       = "accept"
      status       = "active"
      src_cidr {
        ipv4 = ["198.19.0.0/16"]
        ipv6 = []
      }
    }
  }
}
