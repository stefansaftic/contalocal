# Single VPS lab

The smallest useful lab: **one guest**, the way most customers start. It is
plain OpenTofu against the Contabo-compatible API and needs no special
emulator flags:

- **One instance** on the default `container` guest runtime (a lightweight
  Docker container, not a systemd image).
- **nginx** installed by cloud-init (`user_data`) and listening on port 80.
- **One enforced firewall** allowing only SSH and HTTP/HTTPS.
- **Edge proxy** access at `http://vmd1.server.localhost:8080`, so no port
  publishing is required.

This is the lab to read first if you want to see the API, provider, user-data
and firewall working together without a multi-host topology.

## What is in this directory

| File | Purpose |
|---|---|
| `versions.tf` | Terraform version and the pinned provider (`hayone1/contabo`) |
| `providers.tf` | Provider configuration, pointed at the emulator |
| `variables.tf` | Image, product, region, root password and edge port |
| `main.tf` | Secret, instance and firewall |
| `cloud-init/web.yaml` | Installs nginx, writes the page and starts it |
| `outputs.tf` | Instance id, public addresses, site URL and login user |
| `terraform.tfvars.example` | Copy to `terraform.tfvars` to override defaults |

Provider binaries, the lock file, state and `terraform.tfvars` are gitignored:
`tofu init` downloads the provider for *your* OS and CPU architecture.

## Prerequisites

1. A container engine (Docker Desktop, OrbStack, Colima, Podman...) with
   internet access, because the guest installs nginx with apt.
2. OpenTofu 1.6+ (`tofu`) or Terraform 1.6+.
3. The emulator running with its defaults (the `container` guest runtime is
   the default):

   ```bash
   # in the repository root
   make run
   ```

   No `CONTA_LOCAL_GUEST_RUNTIME` override is needed. The edge proxy listens on
   `127.0.0.1:8080` and forwards to port 80 inside the guest.

## Run it

```bash
cd labs/single-vps
tofu init
cp terraform.tfvars.example terraform.tfvars   # optional
tofu apply
```

The apply returns as soon as the instance is created; cloud-init keeps
installing nginx in the background for a minute or two. Follow it with:

```bash
docker exec contalocal-$(tofu output -raw instance_id) \
  tail -f /var/log/contalocal-init.log
```

Then open the site:

```bash
tofu output url
curl -s "$(tofu output -raw url)" | head -5
```

The firewall is visible inside the guest:

```bash
docker exec contalocal-$(tofu output -raw instance_id) \
  iptables -S CONTA_LOCAL_FW
```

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
- **No private network and no systemd.** One guest does not need either, and
  the lightweight runtime keeps the lab fast. Use the
  [`coolify`](../coolify/) lab when you need a real init system, Docker-in-Docker
  or a private network between hosts.
- **The lab is stateful only as long as the emulator store is.** The emulator
  keeps instances in memory unless you point it at the SQLite store; restarting
  it removes the guest and `tofu apply` recreates it.
- **Password policy.** The API enforces the real policy: upper and lower case
  plus either one digit with two special characters or three digits with one
  special character. The default satisfies it.
- **Reset** with `tofu destroy` (see the workaround above) or by calling
  `POST /_contalocal/reset` on the emulator.
