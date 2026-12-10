# One VPS, the way most customers start: a single guest on the default
# container runtime, serving a page over HTTP and protected by a firewall.

# The API takes root passwords as secret ids, the same way the real provider
# does.
resource "contabo_secret" "root_password" {
  name  = "single-vps-root"
  type  = "password"
  value = var.root_password
}

resource "contabo_instance" "web" {
  display_name  = "web"
  image_id      = var.image_id
  product_id    = var.product_id
  region        = var.region
  period        = 1
  default_user  = "root"
  root_password = contabo_secret.root_password.id

  user_data = file("${path.module}/cloud-init/web.yaml")
}

# The emulator enforces the rules inside the guest and appends its own
# terminal "block all" rule, so only what is listed here is reachable.
resource "contabo_firewall" "web" {
  name   = "single-vps"
  status = "active"

  instance_ids = [contabo_instance.web.id]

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
  }
}
