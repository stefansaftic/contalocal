# One VPS, the way most customers start: a single guest on the default
# container runtime, serving a hardened page over HTTP and HTTPS and protected
# by an enforced firewall.

# Key-only SSH: the lab generates a P-384 ECDSA key pair and registers the
# public half as an API secret. No root password is created.
resource "tls_private_key" "ssh" {
  algorithm   = "ECDSA"
  ecdsa_curve = "P384"
}

resource "contabo_secret" "ssh" {
  name  = "single-vps-ssh"
  type  = "ssh"
  value = tls_private_key.ssh.public_key_openssh
}

resource "contabo_instance" "web" {
  display_name = "web"
  image_id     = var.image_id
  product_id   = var.product_id
  region       = var.region
  period       = 1
  default_user = "root"
  ssh_keys     = [tonumber(contabo_secret.ssh.id)]

  user_data = templatefile("${path.module}/cloud-init/web.yaml", {
    tls_groups = var.tls_groups
  })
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
