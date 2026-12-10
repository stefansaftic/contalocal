# Coolify lab

Two guests on ContaLocal, provisioned the same way you would provision them on
the real provider:

- **Coolify** - Docker, Traefik and the Coolify dashboard, installed by
  the upstream installer from cloud-init.
- **PostgreSQL** - the database Coolify should use, reachable only through the
  private network.
- **Private network** - both guests join an emulated L2 network
  (`198.19.0.0/22`); the database guest is reachable from the Coolify guest at
  the private address in the `postgres_private_ip` output.
- **Firewall** - one enforced firewall on both guests: SSH, HTTP/HTTPS,
  Coolify's ports (8000, 6001, 6002) and PostgreSQL (5432) from
  `198.19.0.0/16` only. The default `host` firewall mode enforces this at the
  public edge and, like Contabo's cloud firewall, does not filter
  private-network traffic; PostgreSQL is protected by the private network and
  `pg_hba.conf`. With `CONTA_LOCAL_FIREWALL_MODE=guest` the 5432 rule is also
  enforced inside the guests.

Instance ids depend on creation order, so the Terraform outputs (not the
`vmd<id>` names) are the source of truth for which guest is which.

## What is in this directory

| File | Purpose |
|---|---|
| `versions.tf` | Terraform version and the pinned provider (`hayone1/contabo`) |
| `providers.tf` | Provider configuration, pointed at the emulator |
| `variables.tf` | Image, product, region and the two lab passwords |
| `main.tf` | Secret, both instances, private network, firewall |
| `cloud-init/` | `cloud-config` user-data templates for both guests |
| `outputs.tf` | Instance ids, public/private addresses, dashboard URL |
| `terraform.tfvars.example` | Copy to `terraform.tfvars` to override defaults |

Provider binaries, the lock file, state and `terraform.tfvars` are gitignored:
`tofu init` downloads the provider for *your* OS and CPU architecture, so the
lab works unchanged on macOS (Intel or Apple Silicon), Linux and Windows.

## Prerequisites

1. A container engine (Docker Desktop, OrbStack, Colima, Podman...) with at
   least 4 vCPU and 8 GB available, and internet access: the guests install
   packages and Coolify pulls images.
2. OpenTofu 1.6+ (`tofu`) or Terraform 1.6+.
3. The emulator built and running with the systemd guest runtime, because
   Coolify needs a real init system and Docker inside the guest. Coolify's
   dashboard listens on 8000, so point the edge proxy there (the edge listens
   on `127.0.0.1:8080` by default):

   ```bash
   # in the repository root
   CONTA_LOCAL_GUEST_RUNTIME=systemd \
   CONTA_LOCAL_EDGE_PORT=8000 \
   CONTA_LOCAL_PRIVATE_LIFECYCLE=live \
   CONTA_LOCAL_STRICT_ADDONS=false \
   make run
   ```

   The last two settings keep this lab one-shot. The emulator's default is
   `contabo`: joining the first private network requires the `privateNetworking`
   add-on and reports `reinstall` until the instance is reinstalled (additional
   networks report `ok` immediately but their NIC appears after a restart).
   Remove those two settings to exercise that path.

   The runtime is a server-wide default here: `guestRuntime` is an emulator
   extension on the create body and is not part of the provider schema.

## Run it

```bash
cd labs/coolify
tofu init
cp terraform.tfvars.example terraform.tfvars   # optional: change passwords
tofu apply
```

The apply takes a few seconds: instances are created asynchronously, so the
guests finish installing in the background. Watch progress with:

```bash
docker exec contalocal-$(tofu output -raw coolify_instance_id) \
  tail -f /var/log/coolify-install.log
```

`tofu output` gives you everything the lab produces:

```bash
tofu output dashboard            # http://vmd1.server.localhost:8080
tofu output postgres_private_ip  # 198.19.0.2 (example)
tofu output coolify_public_ip
```

## Finish the Coolify onboarding

The provider cannot know your Coolify account, so the first login is manual,
just like on a real server:

1. Open the dashboard URL.
2. Create the first admin account.
3. When the wizard asks for a database, choose **PostgreSQL** and use:
   - host: `tofu output -raw postgres_private_ip`
   - port: `5432`
   - database: `postgres`
   - user: `postgres`
   - password: `var.db_password`

After onboarding, deploy something from the Coolify UI: it runs on the
Docker-in-Docker engine inside `vmd1`.

## Things worth knowing

- **Destroy is a client bug, not the emulator.** Like `cntb cancel instance`,
  `tofu destroy` of `contabo_instance` fails before sending a request (the
  generated client requires a `cancelInstanceRequest` body that the provider
  never sets). Remove the guests, then drop them from state:

  ```bash
  cntb cancel instance <instanceId>
  tofu state rm contabo_instance.coolify contabo_instance.postgres
  tofu destroy
  ```

  The firewall, private network and secret destroy normally.
- **The lab is stateful only as long as the emulator store is.** The emulator
  keeps instances in memory unless you point it at the SQLite store; if you
  restart it, the guests disappear and `tofu apply` recreates them.
- **Password policy.** The API enforces the real policy: upper and lower case
  plus either one digit with two special characters or three digits with one
  special character. The defaults satisfy it; keep that in mind when changing
  them.
- **Firewall mode.** The default `CONTA_LOCAL_FIREWALL_MODE=host` puts the
  Contabo-compatible firewall at the network edge, so it filters public
  traffic (SSH, HTTP/HTTPS, Coolify ports) but not the private network, just
  like the real cloud firewall. Start the emulator with
  `CONTA_LOCAL_FIREWALL_MODE=guest` if you want the emulator's OS-level
  iptables chain to also filter the private network.
- **Private networking lifecycle.** With the emulator defaults, the
  `privateNetworking` add-on is required, the first network reports
  `reinstall`, and additional networks report `ok` immediately but their NIC
  appears only after a restart. This lab starts with
  `CONTA_LOCAL_PRIVATE_LIFECYCLE=live` and `CONTA_LOCAL_STRICT_ADDONS=false`
  so `tofu apply` is one-shot. Remove those settings to exercise the real
  add-on and reinstall/restart path.
- **Coolify's own database** is the one you pick in the wizard. If you want
  Coolify to use `vmd2` for its internal database as well, set the same values
  in the wizard; the private network and PostgreSQL's `pg_hba.conf` already
  allow it. In `host` firewall mode the 5432 rule applies only to public
  traffic, matching Contabo; use `CONTA_LOCAL_FIREWALL_MODE=guest` if you want
  the firewall to filter the private network too.
- **Port 80/443 on the guests** are allowed by the firewall. Coolify's Traefik
  handles the deployed apps; the dashboard itself is reached through the
  emulator's edge proxy (Host routing). The edge listens on
  `CONTA_LOCAL_EDGE_ADDR` (default `127.0.0.1:8080`, exposed here as
  `var.edge_port`) and its target is `CONTA_LOCAL_EDGE_PORT`, which this lab
  needs set to `8000` (Coolify's dashboard port). If you prefer not to use the
  edge, publish the port instead with `CONTA_LOCAL_PUBLISH_PORTS=8000`.
- **Reset the lab** with `tofu destroy` (see the workaround above) or by calling
  `POST /_contalocal/reset` on the emulator, which removes the emulated state
  and the instance containers.
