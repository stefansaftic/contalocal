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
  description = "Site URL through the emulator's edge proxy."
  value       = try("http://${contabo_instance.web.name}.server.localhost:${var.edge_port}", null)
}

output "ssh_user" {
  description = "Default login user for the guest."
  value       = "root"
}
