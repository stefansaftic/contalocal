output "coolify_instance_id" {
  description = "Instance id of the Coolify guest."
  value       = try(contabo_instance.coolify.id, null)
}

output "coolify_name" {
  description = "Hostname of the Coolify guest (vmd<id>), used by the edge proxy."
  value       = try(contabo_instance.coolify.name, null)
}

output "coolify_public_ip" {
  description = "Public IPv4 and IPv6 of the Coolify guest."
  value = try({
    v4 = contabo_instance.coolify.ip_config[0].v4[0].ip
    v6 = contabo_instance.coolify.ip_config[0].v6[0].ip
  }, null)
}

output "postgres_public_ip" {
  description = "Public IPv4 and IPv6 of the PostgreSQL guest."
  value = try({
    v4 = contabo_instance.postgres.ip_config[0].v4[0].ip
    v6 = contabo_instance.postgres.ip_config[0].v6[0].ip
  }, null)
}

output "postgres_private_ip" {
  description = "Private address to enter as the database host in the Coolify onboarding wizard."
  value = try([
    for i in contabo_private_network.lab.instances :
    i.private_ip_config[0].v4[0].ip
    if i.instance_id == tonumber(contabo_instance.postgres.id)
  ][0], null)
}

output "coolify_private_ip" {
  description = "Private address of the Coolify guest."
  value = try([
    for i in contabo_private_network.lab.instances :
    i.private_ip_config[0].v4[0].ip
    if i.instance_id == tonumber(contabo_instance.coolify.id)
  ][0], null)
}

output "dashboard" {
  description = "Where the Coolify UI appears once the installer finishes (Host routing through the emulator edge)."
  value       = try("http://${contabo_instance.coolify.name}.server.localhost:${var.edge_port}", null)
}
