output "instance_id" {
  description = "Instance id of the web guest."
  value       = try(contabo_instance.web.id, null)
}

output "name" {
  description = "Hostname of the guest (vmd<id>), used by the edge proxy."
  value       = try(contabo_instance.web.name, null)
}

output "public_ip" {
  description = "Public IPv4 and IPv6 of the guest."
  value = try({
    v4 = contabo_instance.web.ip_config[0].v4[0].ip
    v6 = contabo_instance.web.ip_config[0].v6[0].ip
  }, null)
}

output "url" {
  description = "Site URL through the emulator's edge proxy (HTTP). The guest also serves HTTPS on 443."
  value       = try("http://${contabo_instance.web.name}.server.localhost:${var.edge_port}", null)
}

output "ssh_user" {
  description = "Default login user for the guest."
  value       = "root"
}

output "ssh_private_key" {
  description = "P-384 private key for the root user. Lab only; store it like any other secret."
  value       = tls_private_key.ssh.private_key_openssh
  sensitive   = true
}

output "ssh_public_key" {
  description = "P-384 public key registered with the API."
  value       = tls_private_key.ssh.public_key_openssh
}

output "tls_note" {
  description = "How to reach the hardened HTTPS listener."
  value       = "HTTPS is served inside the guest on 443. Start the emulator with CONTA_LOCAL_PUBLISH_PORTS=443:8443 to reach it at https://127.0.0.1:8443 (self-signed lab certificate)."
}
