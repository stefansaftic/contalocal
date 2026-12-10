# Single VPS lab

The smallest useful lab: **one guest**, the way most customers start. It is
plain OpenTofu against the Contabo-compatible API and needs no special
emulator flags:

- **One instance** on the default `container` guest runtime (a lightweight
  Docker container, not a systemd image).
- **nginx** installed by cloud-init (`user_data`), serving a page on port 80
  and a P-384 TLS listener on port 443.
- **Key-only SSH** with a generated P-384 ECDSA key, a hybrid post-quantum key
  exchange and P-384 host/user key algorithms.
- **One enforced firewall** at the network edge, allowing only SSH and HTTP/HTTPS.
- **Automatic security updates** via `unattended-upgrades` and `cron`.
- **Edge proxy** access at `http://vmd1.server.localhost:8080`, so no port
  publishing is required for the HTTP demo.

This is the lab to read first if you want to see the API, provider, user-data,
firewall and a hardened service baseline working together without a multi-host
topology.

## What is in this directory

| File | Purpose |
|---|---|
| `versions.tf` | Terraform version and the pinned providers (`hayone1/contabo`, `hashicorp/tls`) |
| `providers.tf` | Provider configuration, pointed at the emulator |
| `variables.tf` | Image, product, region, TLS group preference and edge port |
| `main.tf` | P-384 SSH key pair, SSH secret, instance and firewall |
| `cloud-init/web.yaml` | Installs nginx, writes the page, applies the SSH/TLS/update policy |
| `outputs.tf` | Instance id, addresses, site URL, SSH key and TLS note |
| `terraform.tfvars.example` | Copy to `terraform.tfvars` to override defaults |

Provider binaries, the lock file, state and `terraform.tfvars` are gitignored:
`tofu init` downloads the providers for *your* OS and CPU architecture.

## Prerequisites

1. A container engine (Docker Desktop, OrbStack, Colima, Podman...) with
   internet access, because the guest installs nginx, cron and
   unattended-upgrades with apt on first boot.
2. OpenTofu 1.6+ (`tofu`) or Terraform 1.6+.
3. The emulator running with its defaults (the `container` guest runtime is
   the default):

   ```bash
   # in the repository root
   make run
   ```

   No `CONTA_LOCAL_GUEST_RUNTIME` override is needed. The edge proxy listens on
   `127.0.0.1:8080` and forwards to port 80 inside the guest.

   Firewall rules are enforced by a privileged host-networking helper by
   default. If the engine does not support host networking (for example
   rootless Docker), start it with `CONTA_LOCAL_FIREWALL_MODE=guest` instead.

## Run it

```bash
cd labs/single-vps
tofu init
cp terraform.tfvars.example terraform.tfvars   # optional
tofu apply
```

The apply returns as soon as the instance is created; cloud-init keeps
installing packages in the background for a minute or two. Follow it with:

```bash
docker exec contalocal-$(tofu output -raw instance_id) \
  tail -f /var/log/contalocal-init.log
```

Then open the site:

```bash
tofu output url
curl -s "$(tofu output -raw url)" | head -5
```

By default the rules live in the host-side nftables helper, not in the guest:

```bash
docker exec contalocal-fw-helper \
  nft list table inet cl_fw_$(tofu output -raw instance_id)
```

With `CONTA_LOCAL_FIREWALL_MODE=guest`, the rules move inside the guest:

```bash
docker exec contalocal-$(tofu output -raw instance_id) \
  iptables -S CONTA_LOCAL_FW
```

## Hardened baseline

| Layer | What the lab does |
|---|---|
| SSH access | Key-only (`AuthenticationMethods publickey`), root password login disabled, no forwarding, no tunnels, no X11, `MaxAuthTries 3`, 20 s grace |
| SSH keys | Generated P-384 ECDSA key pair; host and user key algorithms restricted to `ecdsa-sha2-nistp384` |
| SSH key exchange | `sntrup761x25519-sha512@openssh.com` (hybrid post-quantum) first, `ecdh-sha2-nistp384` fallback |
| SSH ciphers/MACs | AEAD ciphers only (`chacha20-poly1305`, `aes256-gcm`) and ETM SHA-2 MACs |
| TLS | P-384 ECDSA certificate, TLS 1.2/1.3, P-384 group preferred, session tickets off, no stapling |
| HTTP headers | HSTS on HTTPS, `nosniff`, `DENY` framing, no-referrer, a restrictive CSP and Permissions-Policy |
| Firewall | Inbound 22/80/443 only at the network edge (host nftables); the API appends a terminal `DROP`. `CONTA_LOCAL_FIREWALL_MODE=guest` uses in-guest iptables instead |
| Patching | `unattended-upgrades` with automatic reboot disabled, driven by `cron` |
| Server tokens | nginx `server_tokens off` |

The private key is in Terraform state and is exposed as the sensitive
`ssh_private_key` output. Treat state as a secret.

### Connect over SSH

```bash
cd labs/single-vps
tofu output -raw ssh_private_key > /tmp/single-vps-key
chmod 600 /tmp/single-vps-key
PORT=$(docker port contalocal-$(tofu output -raw instance_id) 22/tcp | awk -F: '{print $NF}')
ssh -i /tmp/single-vps-key -p "$PORT" \
  -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
  root@127.0.0.1
```

The negotiated algorithms are visible with `-vv`:

```bash
ssh -vv -i /tmp/single-vps-key -p "$PORT" \
  -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
  root@127.0.0.1 true 2>&1 |
  grep -E 'kex: algorithm|kex: host key algorithm'
# kex: algorithm: sntrup761x25519-sha512@openssh.com
# kex: host key algorithm: ecdsa-sha2-nistp384
```

Password authentication is refused:

```bash
ssh -p "$PORT" -o PubkeyAuthentication=no \
  -o PreferredAuthentications=password -o NumberOfPasswordPrompts=0 \
  -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
  root@127.0.0.1 true
# Permission denied (publickey).
```

### Check TLS

The certificate is self-signed for the lab, so verification is disabled in
these checks. The listener is inside the guest:

```bash
docker exec contalocal-$(tofu output -raw instance_id) sh -c \
  'echo | openssl s_client -connect 127.0.0.1:443 -groups P-384 2>/dev/null |
   grep -E "Protocol|Cipher|Server Temp Key|Peer signature type"'
# New, TLSv1.3, Cipher is TLS_AES_256_GCM_SHA384
# Server Temp Key: ECDH, secp384r1, 384 bits
# Peer signature type: ECDSA
```

To reach HTTPS from the host, publish 443 with a fixed host port when starting
the emulator:

```bash
CONTA_LOCAL_PUBLISH_PORTS=443:8443 make run
curl -k https://127.0.0.1:8443/
```

## Post-quantum notes

The SSH layer already negotiates `sntrup761x25519-sha512@openssh.com`, a hybrid
post-quantum key exchange, with P-384 as the fallback. That is the "PQC first,
P-384 interim" posture.

TLS on Ubuntu 24.04 uses OpenSSL 3.0, which does not implement ML-KEM, so the
default `tls_groups = "P-384:X25519"` is the strongest available there. For the
hybrid `X25519MLKEM768` group you need OpenSSL 3.5 (Ubuntu 26.04):

```hcl
image_id   = "f5193fe6-d547-4726-9271-cdb2819833fd" # ubuntu-26.04
tls_groups = "X25519MLKEM768:P-384:X25519"
```

The cloud-init step checks the nginx configuration and falls back to
`P-384:X25519` if the requested PQC group is not available, so a wrong
combination does not take the site down.

## Things worth knowing

- **Destroy is a client bug, not the emulator.** Like `cntb cancel instance`,
  `tofu destroy` of `contabo_instance` fails before sending a request (the
  generated client requires a `cancelInstanceRequest` body that the provider
  never sets). Cancel the guest, drop it from state, then destroy:

  ```bash
  cntb cancel instance <instanceId>
  tofu state rm contabo_instance.web
  tofu destroy
  ```

  The firewall and secret destroy normally.
- **Kernel sysctl hardening is not applied.** The unprivileged container
  runtime mounts `/proc/sys` read-only, so network/kernel knobs cannot be set
  from inside the guest. Use the systemd guest runtime or a real VPS for that
  layer.
- **cloud-init runs once.** The lightweight runtime does not run it again on
  stop/start, so nginx and cron do not auto-start after a restart. Recreate the
  instance for a clean boot, or use the `coolify` lab's systemd runtime when
  lifecycle behaviour matters.
- **The certificate is a lab certificate.** It is P-384, but self-signed.
  Use ACME/Let's Encrypt or your own CA in production.
- **The edge proxy is HTTP-only.** TLS terminates at nginx. Put a
  TLS-terminating proxy in front if the edge itself must speak HTTPS.
- **No private network and no systemd.** One guest does not need either, and
  the lightweight runtime keeps the lab fast. Use the
  [`coolify`](../coolify/) lab when you need a real init system, Docker-in-Docker
  or a private network between hosts.
- **The lab is stateful only as long as the emulator store is.** The emulator
  keeps instances in memory unless you point it at the SQLite store; restarting
  it removes the guest and `tofu apply` recreates it.
- **Reset** with `tofu destroy` (see the workaround above) or by calling
  `POST /_contalocal/reset` on the emulator.
