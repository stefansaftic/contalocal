<p align="center"><img src="docs/logo.svg" width="72" height="72" alt="ContaLocal logo"></p>

# ContaLocal

<p align="center">
  <a href="https://github.com/stefansaftic/contalocal/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/stefansaftic/contalocal/actions/workflows/ci.yml/badge.svg"></a>
  <a href="LICENSE"><img alt="License: Apache 2.0" src="https://img.shields.io/badge/license-Apache%202.0-blue.svg"></a>
  <a href="go.mod"><img alt="Go" src="https://img.shields.io/badge/go-1.26-00ADD8.svg"></a>
</p>

An **unofficial, Apache-2.0** local emulator of the [Contabo API](https://api.contabo.com), in the spirit of LocalStack and Floci. Develop and test Terraform, `cntb` and SDK integrations without touching real infrastructure - with **real Docker-backed VPS guests**, dual-stack addressing, enforced firewalls, private networks, DNS and an S3 gateway.

> Status: early but usable. 156 operations across the services below; every route shape in the OpenAPI spec bundled with `cntb` 1.7 is implemented, and anything else under `/v1/` answers `501` and names the missing operation.

[Overview](#overview) · [Quick start](#quick-start) · [Web console](#web-console) · [Point your clients here](#point-your-clients-here) · [Supported API areas](#supported-api-areas) · [Real workloads](#real-workloads-docker-runtime) · [Configuration](#configuration-environment) · [Labs](#labs) · [Roadmap](#roadmap) · [Contributing](#contributing) · [License](#license)

## Overview

- **Real workloads, not mocks.** Instances are Docker containers running sshd, cloud-init and your `userData`; optionally a full privileged systemd guest. Snapshots commit a real filesystem.
- **Real networking.** Every instance gets its public `198.18.x.y` and `2001:db8::...` addresses, joins a dual-stack shared network, and can join isolated private networks with per-member `privateIpConfig`.
- **Real security.** Assigned firewall rules default to a network-level nftables helper outside the guest, matching Contabo's cloud firewall, with optional in-guest iptables for OS hardening.
- **Clients stay unchanged.** `cntb`, the Terraform provider, `aws`/`rclone`, and plain HTTP all work; compatibility is verified, not assumed.
- **One binary.** API, web console, edge proxy and authoritative DNS server; the S3 data plane is the optional s3gw profile.
- **Reproducible labs.** [`labs/`](labs/) contains complete OpenTofu environments (a single VPS, and Coolify + PostgreSQL) that run here unchanged.

**Not a sandbox.** ContaLocal accepts any OAuth credentials by default, guests share the host kernel, and the systemd runtime is a privileged container with Docker inside. Treat it as local developer infrastructure: do not expose it to the internet. See [SECURITY.md](SECURITY.md).

ContaLocal is an independent project: it is **not affiliated with, endorsed by, or sponsored by Contabo GmbH**. "Contabo" is a trademark of its owner and is used here only to identify the API this emulator implements. See [Trademarks](#trademarks).

## Web console

A built-in console is served at **<http://contalocal.localhost:4580/>** (the root redirects to `/_admin/`). `*.localhost` is reserved for loopback, so it needs no hosts file or DNS setup; <http://localhost:4580/> works too. The console shares the API listener, so change the port once with `CONTA_LOCAL_ADDR` (for example `:9000`); no privileged port is needed. It is embedded in the binary, needs no extra process and talks to the same API your clients use, so every change is immediately visible to `cntb` and Terraform.

![ContaLocal web console](docs/console.png)

- **Instances**: overview, details, public IPv4/IPv6, SSH connection, start/stop/shutdown/restart/rescue, reset password, reinstall (image, user data, runtime override), snapshots (create, rollback, delete), tags, cancel.
- **Private networks**: create, inspect members and their `privateIpConfig`, attach/detach instances.
- **Firewalls**: create, edit inbound rules in a table, add presets, save (applied at the host edge by default), attach/detach instances.
- **DNS**: zones and record CRUD for every supported type.
- **Object storage**: order, rename, cancel, see the S3 endpoint and usage, and manage the gateway's buckets and objects (browse with prefix navigation, upload, download, delete; 64 MB per console upload).
- **Users & roles**: create/edit users and assign roles, create/edit/delete custom roles with a permission picker (API, actions, tags), audit log, API coverage.

Sign in with any credentials unless `CONTA_LOCAL_STRICT_AUTH=true`. The token is kept in the browser tab (`sessionStorage`), not in a cookie; the console is same-origin so there is no CORS setup. It is a local tool: it has the same auth as the API and should not be exposed to the internet. Disable it by listing services explicitly in `CONTA_LOCAL_SERVICES` without `admin`.

## Quick start

```bash
docker compose up --build        # works with Colima, Podman, Docker Engine, ...
# or, with Go installed
go install github.com/stefansaftic/contalocal/cmd/contalocal@latest && contalocal
# or, from a checkout
make run
```

Then open the console at <http://contalocal.localhost:4580/> and create an instance, or use the API directly below.

Firewall rules are enforced by a privileged host-networking helper by default, matching Contabo's network-level firewall. If the engine does not support host networking (rootless Docker, some Docker Desktop setups), start it with `CONTA_LOCAL_FIREWALL_MODE=guest` or `auto` — see [Firewall enforcement modes](#firewall-enforcement-modes).

### Point your clients here

Terraform (the provider defaults are replaced by the emulator's endpoint):

```hcl
provider "contabo" {
  api              = "http://localhost:4580"
  oauth2_token_url = "http://localhost:4580/auth/realms/contalocal/protocol/openid-connect/token"
  # any non-empty oauth2_* / user values; they are the emulator's dev credentials
}
```

`cntb` (flags or the equivalent `CNTB_*` environment variables):

```bash
cntb --api http://localhost:4580 \
  --oauth2-tokenurl http://localhost:4580/auth/realms/contalocal/protocol/openid-connect/token \
  --oauth2-clientid local --oauth2-client-secret local \
  --oauth2-user owner@example.com --oauth2-password lab \
  get instances
```

Plain HTTP: get a token (any credentials are accepted unless `CONTA_LOCAL_STRICT_AUTH=true`), then call the API. Every `/v1` call needs `Authorization: Bearer` and a UUID `x-request-id`:

```bash
B=http://localhost:4580
TOKEN=$(curl -s -d grant_type=password -d client_id=x -d client_secret=y \
  --data-urlencode username=u --data-urlencode password=p \
  $B/auth/realms/contalocal/protocol/openid-connect/token | jq -r .access_token)

curl -s -H "Authorization: Bearer $TOKEN" -H "x-request-id: $(uuidgen)" \
  -H 'Content-Type: application/json' -X POST $B/v1/tags -d '{"name":"web","color":"#0A78C3"}'
```

## Supported API areas

Live list: `GET /_contalocal/coverage` (156 operations), also shown in the console's **API coverage** page.

| Service   | Operations                                         |
|-----------|----------------------------------------------------|
| `tags`    | tags CRUD, tag assignments                         |
| `secrets` | secrets CRUD                                       |
| `images`  | list/get standard images; custom images CRUD + stats. The URL is never fetched; a custom image becomes `downloaded` immediately with size 0 |
| `instances` | create/list/get/patch, reinstall (PUT), cancel, region change, actions: start, stop, shutdown, restart, rescue, resetPassword. Names follow the real scheme: instance `123456789` is `vmd456789` |
| `snapshots` | create/list/get/patch/delete, rollback (shares the `instances` state machine; enable both) |
| `private-networks` | CRUD, assign/unassign instances |
| `users` | CRUD, e-mail flows (reset-password, resend-email-verification, mail-change, recovery-codes: accepted, no mail sent), sso-token, client, client-secret rotation (`PUT /v1/users/client/secret`; persisted, and used by strict auth), is-password-set. Seeds an owner user (`CONTA_LOCAL_API_USER`). S3 credentials are served by `object-storages` (fixed local key pair) |
| `roles` | CRUD, real api-permissions list. Seeds the seven real default roles (Full Access, S3 Read, S3 Read and Write, Billing, Technician, Abuse & Fraud, Invoice; 403 on change). Permissions are enforced when `CONTA_LOCAL_STRICT_AUTH=true`: each operation is checked against the caller's roles by `apiName` and action (CREATE/READ/UPDATE/DELETE), with `admin` roles and the account owner bypassing the check. Tag-scoped permissions are applied to operations on a concrete resource (instance, image, object storage, private network, VIP, firewall, DNS zone), which must carry one of the permission's tags; list and create routes are not filtered |
| `firewalls` | CRUD, PUT rules, assign/unassign instances, the 34 real preset rules. Rules are validated (protocol, ports/ranges, CIDRs) and the real default "Block all traffic" rule is appended. By default rules are **enforced at the network edge** in a privileged host-nftables helper, outside the guest; `CONTA_LOCAL_FIREWALL_MODE=guest` enforces them inside the guest with stateful `iptables`/`ip6tables`. Changes are applied immediately and at startup, and removed when the firewall is deactivated, unassigned or deleted. An instance may belong to several firewalls: their allow rules combine, with one terminal block. Deleting an attached firewall returns `409`; unassign it first |
| `data-centers` | `GET /v1/data-centers` with the 15 real data centers, their capabilities and `s3Url` values (used by `cntb get datacenters`) |
| `object-storages` | The object-storage ordering/metadata API (`/v1/object-storages`): list/create/get, rename, resize/autoscaling, usage stats and cancel. Usage statistics are read live from the gateway (SigV4 listing of buckets and objects). One storage per region (`EU`, `US-central`, `SIN`). Also serves `GET /v1/users/{userId}/object-storages/credentials` with the local gateway's key pair (rotation returns 501). The returned `s3Url` points at the local S3 gateway (`CONTA_LOCAL_S3_URL`). The actual S3 API is **s3gw** (Ceph RGW), not emulated by this process |
| `audits` | Audit trail for tags, tag assignments, secrets, private networks, VIPs, users, roles, firewalls, instances, instance actions, images, snapshots, DNS zones, DNS records, object storages, domains and handles (the matching `/audits` endpoints). Recorded by a middleware from successful POST/PUT/PATCH/DELETE calls, so it is stateful and survives restarts with the SQLite store. `changes.new` holds the request body (secret values redacted); `changes.prev` holds the stored resource as it was before the change; `changedBy` resolves the caller's token to a user when possible (the seeded owner otherwise). DNS bulk-delete is not audited. Enable it together with the services you want audited |
| `vips` | list/get, assign/unassign to instances. A pool of 5 documentation-range IPs (203.0.113.11-15) is seeded on first use, since the real API cannot create VIPs. Metadata only: the address is not added to the container. Instance removal releases the VIP. |
| `me` | `/v1/me/accounts`, make-default and switch-account. One tenant/customer; switch-account mints a working token for an existing user |
| `domains` | Domains and handles: list/create/get/update, cancel/revoke, auth code, transfer-out confirm/revoke, handle CRUD + default, and the domain availability check. Metadata only: no registrar is contacted and no DNS zone is created automatically |
| `troubleshooting` | Checks, check collections, remedies and the check-collection templates they reference. Checks are evaluated synchronously from the emulated instance state (status, snapshots, firewall assignment) instead of being queued for the provider's agent; remedies are recorded, not executed. Reports the real status values (`queued`, `running`, `skipped`, `cancelled`, `failed`, `warn`, `successful`), supports nested collection templates, and filters with `excludeCheckStatuses` |
| `dns` | PTR records (list/get/create/update/delete) and DNS zones with their records. Every instance automatically gets PTRs for its primary IPv4 and IPv6 pointing at `<name>.<instance domain>` (default `contalocal.internal`) with TTL 86400; they are removed when the instance is cancelled. As in the real API, PTR create/delete accept IPv6 only. Zones support list/create/get/delete and are seeded with the three ContaLocal NS records (`ns1`/`ns2`/`ns3.contalocal.internal`). Records support list/create/update/delete/bulk delete for `A`, `AAAA`, `CAA`, `CNAME`, `MX`, `SRV` and `TXT`; `NS`/`SOA` are emulator-managed. A small authoritative DNS server on UDP/TCP `127.0.0.1:15353` answers instance `A`/`AAAA`, `PTR`, and the records, `SOA` and `NS` of every zone |

Instances move through `provisioning -> installing -> running` with a configurable delay. With a container engine reachable they are **real workloads** (see below); otherwise they are metadata-only. `GET .../products/available` returns an empty list (matching the real V153 instance). `GET .../regionChange/check` returns `204`, and `POST .../regionChange` accepts `{region, method}` and applies the new region/data center immediately while returning a ticket number. The `upgrade` endpoint accepts the `privateNetworking` and `backup` add-ons and rejects re-adding one with `409`, like the live API. An `offerId` still returns `501`: the live API accepts the field and answers with an upgrade envelope, but the emulator does not perform product resizes.

## Real workloads (Docker runtime)

With `CONTA_LOCAL_RUNTIME=auto` (default) the emulator uses any Docker-API-compatible engine it finds and falls back to metadata-only if none answers. It talks to the engine socket directly, so **Colima, Podman, Rancher Desktop, OrbStack and Docker Engine all work; Docker Desktop is not required**. Discovery order: `CONTA_LOCAL_DOCKER_HOST`, `DOCKER_HOST`, active `docker context`, `~/.colima/*/docker.sock`, Rancher Desktop, OrbStack, Podman, `/var/run/docker.sock`. An endpoint you set explicitly but that does not answer is an error, not a silent fallback.

Each instance becomes one container running sshd (an image per base OS is built on first use, which needs network). The default user, `sshKeys` and `rootPassword` secrets are applied inside it. Find how to connect:

```bash
curl -s localhost:4580/_contalocal/instances/<instanceId>/connection
# {"host":"127.0.0.1","port":50924,"user":"admin","ssh":"ssh -p 50924 admin@127.0.0.1",...}
```

How API operations map: create/reinstall = new container (reinstall wipes data), stop/shutdown = stop, start/restart = start/restart, resetPassword = re-apply credentials in place (persisted across restarts), cancel = remove container. The SSH port stays the same across stop/start. Containers carry the label `contalocal.instance`; on startup, containers for instances the store does not know are removed, and `POST /_contalocal/reset` removes all of them.

### Systemd guest mode (Floci-style)

`CONTA_LOCAL_GUEST_RUNTIME=systemd` runs each instance as a privileged systemd guest instead of the lightweight `tail -f /dev/null` container, mirroring Floci's systemd AMIs:

```bash
CONTA_LOCAL_GUEST_RUNTIME=systemd make run
```

The setting is only the default: pass `guestRuntime` (`container` or `systemd`) in an instance create or reinstall body to choose per instance, so a lab can mix a heavyweight systemd guest with lightweight ones. Reinstall with `guestRuntime: ""` resets the instance to the default.

- Only apt-based images (Ubuntu/Debian) are supported; the image installs `systemd`, `cloud-init`, sshd, dbus and an FQDN from the NoCloud seed.
- systemd is PID 1; the container runs privileged with a private cgroup namespace, tmpfs `/run` and `/run/lock`, and getty units masked.
- cloud-init runs on boot through its own systemd units. The API's `sshKeys`/`rootPassword` are applied before boot and re-applied after `cloud-final`.
- `/etc/docker/daemon.json` is preconfigured with the `vfs` storage driver, so Docker-in-Docker works on OrbStack/Colima (overlay-on-overlay fails there). Docker itself is not preinstalled; install it in the guest as you would on a VPS.
- This is still a container sharing the host kernel. Privileged systemd guests are not a security boundary; run only trusted workloads.
- The lightweight default remains `container`, so existing tests and fast API-only workflows do not pay the systemd cost.

### Firewall enforcement modes

`CONTA_LOCAL_FIREWALL_MODE=host` (the default) runs a small privileged helper container named `contalocal-fw-helper` with host networking and `NET_ADMIN`. The helper installs per-instance nftables tables in the host's `output` and `forward` paths, so rules are enforced before traffic reaches the guest, like Contabo's cloud firewall. Published ports, the edge proxy and SSH port mappings are covered; private-network (macvlan) traffic is not, matching Contabo. The helper image is built from Alpine + nftables on first use and therefore needs network once.

`guest` keeps the previous behaviour: stateful `iptables`/`ip6tables` inside the guest, re-applied at boot. It also filters private-network traffic and is useful as an OS-hardening layer, but it is not where a Contabo cloud firewall lives. `auto` prefers host and falls back to guest with a warning.

Host mode needs an engine that supports host networking and `NET_ADMIN`; rootless Docker and some Docker Desktop configurations cannot use it. Use `CONTA_LOCAL_FIREWALL_MODE=guest` as the portable fallback. Source-CIDR rules are evaluated against the emulator host's address for local edge/SSH connections, not the original external client address, because those connections are proxied locally.

### Shared edge network and endpoint injection

Every instance joins the `contalocal-edge` Docker network with aliases for its short name and FQDN:

```text
vmd1
vmd1.<instance domain>
```

Instances can therefore resolve and reach each other directly (`ssh vmd2`, `curl http://vmd2:8080`). Each guest also receives the emulator endpoint:

```text
CONTA_LOCAL_API_URL=http://host.docker.internal:4580
CONTA_LOCAL_API_URL=http://host.docker.internal:4580
```

The values are written to the container environment, `/etc/environment` and `/etc/profile.d/contalocal.sh`. `host.docker.internal` is added with Docker's `host-gateway` mapping.

### Published ports

By default only SSH is published. To expose HTTP or other TCP workloads like a VPS:

```bash
CONTA_LOCAL_PUBLISH_PORTS=80,443 make run
```

Each port is published on `CONTA_LOCAL_BIND_ADDR` with a random host port. A fixed host port can be requested as `container:host`:

```bash
CONTA_LOCAL_PUBLISH_PORTS=80:8080,443:8443 make run
```

`GET /_contalocal/instances/<id>/connection` reports the mapping under `ports`, for example `{"80/tcp": 8080}`. Fixed host ports cannot be shared by several running instances; use random mappings or a single primary instance. The instance's workload must listen on `0.0.0.0`, not `127.0.0.1`.

### HTTP edge proxy (`vmd1.server.localhost`)

The emulator runs a LocalStack-style HTTP edge proxy on `127.0.0.1:8080` by default. It routes by `Host` to the instance's port 80:

```bash
curl http://vmd1.server.localhost:8080/
```

- `*.localhost` resolves to loopback on macOS and most Linux systems, with no DNS or `/etc/hosts` setup.
- `.localhost` is **not** HSTS, so browsers load it over plain HTTP.
- The same proxy accepts `vmd1.<CONTA_LOCAL_INSTANCE_DOMAIN>` and `vmd1.contalocal.internal`.
- The target container port is `CONTA_LOCAL_EDGE_PORT` (default `80`); the instance must listen on `0.0.0.0`.
- Port 80 is automatically published for each instance while the edge proxy is enabled.
- Disable the proxy with `CONTA_LOCAL_EDGE_ADDR=""`.

This is only HTTP forwarding: there is no TLS termination. `.localhost` avoids the HSTS problem, but `.dev` hostnames still need HTTPS in browsers. SSH continues to use the per-instance port or generated SSH config.

Snapshots and private networks on the Docker runtime:
- **Snapshot** = `docker commit` of the instance (filesystem state; running processes and memory are not captured). **Rollback** recreates the container from the snapshot image with the same SSH port, so files and credentials return to their snapshot state; like the real API it deletes every snapshot newer than the one you roll back to. The instance keeps reporting `running` during the rollback, as observed on the live API, and the response's `_links.self` points at the `/rollback` endpoint. Rollback restores the disk only; instance metadata such as `imageId`, `sshKeys` and `userData` is not rewritten, matching live.
- **Private network** = an isolated L2 network (macvlan on the engine uplink, or an internal bridge when macvlan is unavailable) with its own `/22` from `CONTA_LOCAL_PRIVATE_POOL` (default `10.0.0.0/8`, so `10.0.0.0/22`, `10.0.4.0/22`, ...; set it to `198.19.0.0/16` when local Docker, Tailscale or VPN networks already use 10.x). The first member gets the first usable address (`.1`), then `.2`, ...; the interface has only a subnet route, no gateway, and `privateIpConfig.gateway` is the network address (for example `10.0.0.0`), matching the live API. Members reach each other and nothing outside the network can reach them. Joining requires the `privateNetworking` add-on by default. The default lifecycle matches Contabo: the first network reserves the address and reports `reinstall`, while additional networks report `ok` immediately but their NIC only appears after the next restart. A reinstall/restart activates the interface and sets `ok`. Deleting a network that still has members returns `409`; unassign them first. The member's `privateIpConfig` lists every private IP the instance owns across its networks, like the live API. `CONTA_LOCAL_PRIVATE_LIFECYCLE=live` attaches immediately and `CONTA_LOCAL_STRICT_ADDONS=false` skips the add-on, which keeps one-shot labs simple. Membership survives reinstall and rollback. Assigning needs the instance to be `running` or `stopped`, in the network's region. `CONTA_LOCAL_MACVLAN_PARENT` selects the uplink interface (default `eth0`).
- **Public address** = every instance joins the shared public network (`198.18.0.0/16` plus `2001:db8::/64`) with the exact `198.18.x.y` and `2001:db8::...` the API reports, so guests talk to each other over their public addresses (IPv4 and IPv6, and resolve each other by name/FQDN) instead of a flat hidden bridge.
- Snapshot images and networks carry labels. Orphans (e.g. after starting with an empty store) are removed on startup, and `POST /_contalocal/reset` removes everything. A snapshot image may linger if an engine refuses to delete one a container still builds on; this is logged.

`userData` and metadata:
- Instance images install cloud-init. On create/reinstall, the driver copies a NoCloud seed (`meta-data` + `user-data`) into `/var/lib/cloud/seed/nocloud` before the container starts.
- Shell `userData` (`#!...`) runs directly. `#cloud-config` is processed by cloud-init with a reduced module list: `bootcmd`, `write_files`, `users`, `ssh`, `set_passwords`, `timezone`, `runcmd`, and package installation. Network, filesystem and locale modules are disabled because Docker/minimal images own or lack those.
- Cloud-init runs once in the background after sshd is up; logs are in `/var/log/contalocal-init.log` and the marker is `/var/lib/cloud/.contalocal-init-done`. API `sshKeys`/`rootPassword` are re-applied after cloud-init.
- The instance FQDN is `<name>.<CONTA_LOCAL_INSTANCE_DOMAIN>` (default `vmd<id>.contalocal.internal`). It is written to the NoCloud `meta-data`, to `/etc/cloud/cloud.cfg.d/99-contalocal-host.cfg`, and into `/etc/hosts`; the short hostname stays `vmd<id>`, matching the real VPS. User `userData` can still override `fqdn`.
- Live validation (December 2026): Contabo merges `userData` into its own default cloud-config. On a real VPS both `write_files` and `runcmd` ran; Contabo's own `bootcmd` (the `PermitRootLogin`/`sshd` snippet) failed and left `cloud-init status` at `error`, without blocking the final modules. Providing SSH keys does not disable password authentication on the live platform, and a snapshot rollback restores the disk but leaves the instance's `sshKeys` metadata unchanged. The API omits `sshKeys` entirely while no keys are configured.
- `packages`/`package_upgrade` need network and can take a while. The real VPS also uses a NoCloud/ConfigDrive seed; it does **not** expose `169.254.169.254`.

DNS:
- The `dns` service also runs a real authoritative DNS server on UDP and TCP at `127.0.0.1:15353` (`CONTA_LOCAL_DNS_ADDR`, empty disables it; the Docker image binds `:15353`).
- It answers `A`/`AAAA` for `vmd<id>.<instance domain>` (and for the canonical `contalocal.internal` zone) from the instance's `ipConfig`, reverse `PTR` for both address families from the same PTR records, and `SOA`/`NS` for both zones.
- It also serves every zone created through `POST /v1/dns/zones`, including all record types the API accepts and the seeded `NS` records. Zone records take precedence over the instance lookup for the same owner name.
- Zone CRUD:
  ```bash
  curl -s -X POST "$API/v1/dns/zones" -H "Authorization: Bearer $TOKEN" \
    -H "x-request-id: $(uuidgen)" -H 'Content-Type: application/json' \
    -d '{"zoneName":"example.com"}'
  curl -s -X POST "$API/v1/dns/zones/example.com/records" \
    -H "Authorization: Bearer $TOKEN" -H "x-request-id: $(uuidgen)" \
    -H 'Content-Type: application/json' \
    -d '{"name":"www","type":"A","ttl":3600,"prio":0,"data":"203.0.113.10"}'
  dig @127.0.0.1 -p 15353 www.example.com A
  ```
- A new zone is seeded with `ns1.contalocal.internal`, `ns2.contalocal.internal` and `ns3.contalocal.internal` at the apex, matching what the Terraform provider reads for `name_servers`. The API does not allow writing `NS`/`SOA` records; `SOA` is synthesised by the DNS server.
- Record names are stored relative to the zone: `@`, the zone name and fully qualified names are accepted and normalised; the apex is returned as an empty name. Type-specific fields are `prio` (MX/SRV), `weight`/`port` (SRV), `flag`/`tag` (CAA); other fields are `null`.
- The API's 14,400-second TTL minimum is not enforced, and there is no DNSSEC or zone transfer (`AXFR`). DNS zones are separate from the `CONTA_LOCAL_INSTANCE_DOMAIN` zone; both are served at the same time.

- Set `CONTA_LOCAL_INSTANCE_DOMAIN=example.test` to use your own wildcard domain; the emulator then uses `vmd<id>.example.test` in PTRs, cloud-init and DNS.
- The addresses are the emulated API addresses (`198.18.0.0/15` and `2001:db8::/32`), so DNS is faithful but those addresses are not routable. SSH is still on the published `127.0.0.1:<port>`.
- Examples:
  ```bash
  dig @127.0.0.1 -p 15353 vmd1.contalocal.internal A
  dig @127.0.0.1 -p 15353 vmd1.contalocal.internal AAAA
  dig @127.0.0.1 -p 15353 -x 198.18.0.2
  ```
- To use the standard port 53, run the emulator with the required privileges and set `CONTA_LOCAL_DNS_ADDR=127.0.0.1:53`.
- To make the exact names resolve system-wide on macOS without changing the port, point the domain at the emulator's DNS server once (requires `sudo`):
  ```bash
  sudo mkdir -p /etc/resolver
  printf 'nameserver 127.0.0.1\nport 15353\n' | sudo tee /etc/resolver/contalocal.internal
  sudo killall -HUP mDNSResponder
  dig vmd1.contalocal.internal A
  ```
  This is the same idea as LocalStack's `*.localhost.localstack.cloud`: LocalStack owns that domain and publishes a wildcard to `127.0.0.1`; ContaLocal owns `contalocal.internal`, so the local resolver has to be pointed at the emulator instead.
- A zero-config alias also works because `*.localhost` is reserved for loopback on macOS and most Linux systems: `vmd1.contalocal.internal.localhost` resolves to `127.0.0.1`/`::1` without any resolver setup. It points at the loopback interface, not at the emulated `198.18.x.x` instance address, and SSH still uses the published port.
- If you own a domain, the LocalStack-style approach works too: publish a wildcard record (for example `*.example.test A 127.0.0.1`, DNS-only), set `CONTA_LOCAL_INSTANCE_DOMAIN=example.test`, and `vmd1.example.test` resolves from any host without a local resolver.
- `.dev` is HSTS-preloaded (`dev` is a Chromium `public-suffix` entry with `include_subdomains`), so browsers rewrite `http://` to `https://`. `curl` still works over HTTP. Use a `.test` domain or terminate TLS for browser testing.

### Object storage (S3)

The management API is implemented; the S3 data plane is **s3gw**, a single-container Ceph RADOS Gateway. This is the closest local match to ContaLocal's Ceph RGW: the same S3 implementation family, the same kind of gaps (for example, bucket logging is not supported), and the standard S3 API used by `aws`, `rclone` and `restic`.

Why s3gw rather than MinIO:

- ContaLocal's object storage is Ceph RGW; s3gw is Ceph RGW with an `sfs` backend, so request/response quirks are much closer than those of a different S3 implementation.
- It is small (one container, ports `7480`/`7481`) and persists to a volume.
- MinIO's community repository was archived and its Docker Hub images were removed in September 2026; a full Ceph cluster is too heavy for a local emulator. Garage/SeaweedFS are cross-arch alternatives but less faithful.
- s3gw is amd64-only. On Apple Silicon, OrbStack/Docker Desktop runs it with x86_64 emulation; on arm64 Linux use `qemu`/`binfmt` or another gateway.

Start it (the first run generates `certs/ca.crt` and `certs/server.crt`):

```bash
make s3
# or: make certs && docker compose --profile object-storage up
```

`s3gw` serves HTTPS on `7481` and plain HTTP on `7480`. The emulator returns `https://127.0.0.1:7481` as `s3Url`, because real clients (`cntb`, the Terraform provider and minio-go) force TLS. The standalone s3gw image seeds the credentials `test` / `test` and an `us-east-1`-style region; the emulator defaults match.

The admin endpoint returns the endpoint, internal endpoint and credentials:

```bash
curl -s http://localhost:4580/_contalocal/object-storage | jq
```

This admin endpoint is unauthenticated, like the other `/_contalocal` routes; run the emulator on a trusted host or network.

The console browses and edits the gateway through the same admin surface, so no extra credentials are needed: `GET /_contalocal/s3/buckets`, `PUT|DELETE /_contalocal/s3/buckets/<bucket>`, `GET /_contalocal/s3/buckets/<bucket>/objects?prefix=<prefix>`, `GET|PUT|DELETE /_contalocal/s3/buckets/<bucket>/object?key=<key>`. They list buckets and objects (with folder prefixes and continuation tokens), download, upload and delete. Console uploads are limited to 64 MB; use `aws s3` or `rclone` for larger objects.

The documented user credential endpoints are served too:

```bash
curl -s "$API/v1/users/<userId>/object-storages/credentials" \
  -H "Authorization: Bearer $TOKEN" -H "x-request-id: $(uuidgen)" | jq
```

They return the local gateway's `accessKey`/`secretKey` for each object storage. They are the same fixed pair for every storage; `PATCH .../credentials/<id>` (secret rotation) returns `501`, because the gateway secret is fixed.

Use it with the AWS CLI:

```bash
export AWS_ACCESS_KEY_ID=test AWS_SECRET_ACCESS_KEY=test
export AWS_REQUEST_CHECKSUM_CALCULATION=when_required
export AWS_RESPONSE_CHECKSUM_VALIDATION=when_required
export AWS_S3_ADDRESSING_STYLE=path
aws --endpoint-url https://127.0.0.1:7481 --ca-bundle certs/ca.crt s3 mb s3://backups
aws --endpoint-url https://127.0.0.1:7481 --ca-bundle certs/ca.crt s3 cp backup.tar.gz s3://backups/
```

`AWS_S3_ADDRESSING_STYLE=path` is required for an IP endpoint: virtual-host style (`bucket.127.0.0.1`) does not match the certificate. The checksum environment variables avoid `XAmzContentSHA256Mismatch` from the Ceph RGW version inside s3gw, the same class of compatibility caveat ContaLocal documents.

Instances receive the gateway endpoint, credentials and CA automatically:

```text
CONTA_LOCAL_S3_URL=https://host.docker.internal:7481
AWS_ENDPOINT_URL=https://host.docker.internal:7481
AWS_ACCESS_KEY_ID=test
AWS_SECRET_ACCESS_KEY=test
AWS_DEFAULT_REGION=us-east-1
SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
AWS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt
REQUESTS_CA_BUNDLE=/etc/ssl/certs/ca-certificates.crt
NODE_EXTRA_CA_CERTS=/usr/local/share/ca-certificates/contalocal-s3.crt
```

The CA is written to `/usr/local/share/ca-certificates/contalocal-s3.crt` and added to the system bundle; the variables are also in `/etc/environment` and `/etc/profile.d/contalocal-s3*.sh`.

Object-storage API examples:

```bash
curl -s -X POST "$API/v1/object-storages" -H "Authorization: Bearer $TOKEN" \
  -H "x-request-id: $(uuidgen)" -H 'Content-Type: application/json' \
  -d '{"region":"EU","totalPurchasedSpaceTB":0.25,"displayName":"Backups"}'
curl -s "$API/v1/object-storages" -H "Authorization: Bearer $TOKEN" -H "x-request-id: $(uuidgen)"
curl -s -X POST "$API/v1/object-storages/<id>/resize" -H "Authorization: Bearer $TOKEN" \
  -H "x-request-id: $(uuidgen)" -H 'Content-Type: application/json' \
  -d '{"totalPurchasedSpaceTB":1}'
curl -s -X PATCH "$API/v1/object-storages/<id>/cancel" -H "Authorization: Bearer $TOKEN" \
  -H "x-request-id: $(uuidgen)" -H 'Content-Type: application/json' -d '{"cancelDate":"2030-01-01"}'
```

Real-client notes:

- `cntb` 1.7: create/list/get/resize/update/history/cancel, user credentials, buckets, object list/download/delete work with `SSL_CERT_FILE=./certs/ca.crt`. `cntb create object` is broken in cntb itself (it swaps the object name and local path in `FPutObject`); use `aws s3 cp` to upload. `cntb get object` writes `./<key>`, so create the key directory first. `cntb cancel instance` panics in 1.7: its generated client requires a `CancelInstanceRequest` body that the command never sets, so `HandleErrors` dereferences a nil HTTP response; cancel through the API (`POST /v1/compute/instances/<id>/cancel` with `{}`) instead.
- OpenTofu 1.13 + `hayone1/contabo` 0.3.4: DNS zones and all record types, object storage and bucket create/read, rename, resize/autoscaling, a no-drift plan and destroy of DNS/bucket work. `terraform destroy` of the object storage fails client-side (`cancelObjectStorageRequest is required`), the same class of generated-client bug as `terraform destroy` of an instance; cancel with `cntb cancel objectStorage <id>` and `tofu state rm`.
- Region change has no cntb or Terraform surface; it remains covered by the API and Go tests.

Limitations: usage statistics are read from the gateway with SigV4, so they need the gateway running and its CA (`CONTA_LOCAL_S3_CA`, default `certs/ca.crt`); the gateway is a single endpoint, so every subscription reports the same gateway-wide totals, and the figures are `0` while it is down. Cancelling records a date rather than deleting data, and the metadata API allows one storage per region. s3gw does not implement bucket policies, IAM/STS or replication; bucket logging is unsupported, matching ContaLocal's documented limitation. The s3gw project's tagged releases stopped in 2023; the image is a stable Ceph RGW build but is not actively developed. The S3 credentials are the gateway's fixed `test`/`test` pair; changing `CONTA_LOCAL_S3_ACCESS_KEY`/`CONTA_LOCAL_S3_SECRET_KEY` only changes what the emulator injects, not the gateway.

Limits of the approximation:
- Containers share the host kernel; there is no real VM, disk image or boot process. Even the systemd guest shares the Docker host kernel and is privileged. `userData` is delivered through a NoCloud seed and executed once by cloud-init (shell scripts and cloud-config); there is no `169.254.169.254` metadata service, matching real VPS deployments, which also uses a NoCloud/ConfigDrive seed.
- `rescue` is simulated (status changes, container keeps running). `shutdown` is mapped to stop: the live API's graceful shutdown took about two minutes, while `stop` is immediate.
- Firewall changes apply immediately in the emulator. The live platform took roughly 10-25 seconds to enforce a new assignment, unassignment or status change. Multiple firewalls attached to one instance combine additively, with a single terminal block; deleting an attached firewall is rejected until it is unassigned.
- By default the firewall is a host-side nftables table, so it filters public-edge traffic (edge proxy, published ports and SSH mappings) but not private-network (macvlan) traffic, matching Contabo. `CONTA_LOCAL_FIREWALL_MODE=guest` moves it into the guest's network namespace, where it also filters private networks but not forwarded traffic of a nested Docker engine inside the guest. Private networks carry IPv4 only; the public network is dual-stack.
- Private networking is emulated in the data plane (isolated network, per-member `privateIpConfig`) and the `privateNetworking` add-on is required by default. The default lifecycle reports `reinstall` for the first network and `ok` for additional ones, with their NIC pending until the next restart. Use `CONTA_LOCAL_PRIVATE_LIFECYCLE=live` and `CONTA_LOCAL_STRICT_ADDONS=false` to attach immediately without the add-on, which is convenient for one-shot labs. The live platform reboots a guest to remove a detached NIC; the emulator disconnects it immediately.
- CPU and RAM limits come from the emulated plan but are clamped to what the engine has (a small Colima VM will not give you 8 GB). Set `CONTA_LOCAL_RESOURCE_LIMITS=false` to omit Docker limits entirely, so several large guests can share the engine.
- Only standard Linux images map to a container image; custom images fail with a clear error on this runtime.
- SSH ports are bound to `127.0.0.1` (`CONTA_LOCAL_BIND_ADDR` to change). If the emulator itself runs in a container, mount the engine socket and set `CONTA_LOCAL_DOCKER_HOST` accordingly.

Emulator behaviour that differs from the real API:
- Standard images and the 15 data centers are captured from the public API (48 images, real ids/names/sizes/status). Every plain Linux image maps to its official container image (Ubuntu 22.04/24.04/26.04, Debian 12/13, Fedora 42/43, AlmaLinux 8/9/10, Rocky Linux 8/9/10, CentOS Stream 9, openSUSE Leap 15.6, Arch Linux); control-panel/GPU variants and Windows images have no container mapping and fail with a clear error. Product ids, names, CPU, RAM and disk sizes come from the public 2026 pricing pages; actual container CPU/RAM are clamped to the engine. Add-on ids remain placeholders because they are only visible on an existing instance.
- `cancel` with no date (or today/past) removes the instance immediately; a future `cancelDate` only records the date.
- Actions return `400` when the instance is already running/stopped (`start` on running, `stop`/`shutdown` on stopped), matching the live API, and `restart` also starts a stopped instance. Other conflicts (for example an instance that is still installing) return `409`.
- Custom images are accepted without a product or add-on. The real API returns `402` until the account has a product that supports custom images; the emulator keeps the local create flow working and never fetches the URL. Real images report `downloading` → `downloaded` and get their size from the source; the emulator reports `downloaded` immediately with size 0. The quota defaults to 25 GB (`CONTA_LOCAL_IMAGE_QUOTA_MB`). The real image PATCH response duplicates the id in `_links.self`; the emulator returns the correct single-id URL.
- List pagination follows the real API: `size` is capped at 100, `size=0` uses the default page size of 10, empty results have `totalPages: 0`, and `_links` always contains `previous`/`next`/`last` (empty strings when unused). Error bodies are `{statusCode, message}` without an `error` field.
- Resource names are unique and case-sensitive, like the live API: creating or renaming a tag, secret, firewall or private network to an existing name returns `409` with `Entry <Kind> is not unique by name = <name>`. Password secrets only need at least 8 characters; the live API does not enforce character classes. An invalid private-network region returns `404` (`No datacenter found by region = '<region>'`), and joining a network from another region returns `409`.
- Credentials are secret IDs: `rootPassword` is a password secret and `sshKeys` are SSH-key secrets. On a real VPS `rootPassword` sets the password of `defaultUser`, not necessarily root: with `defaultUser: admin`, admin logged in with the secret password while root was left without it. `resetPassword` returned `201` with action `resetPassword`; the first reset took effect immediately, but repeated resets kept returning `201` without changing the password again, so a snapshot rollback was needed to restore the original. The emulator applies every reset. The live API omits `sshKeys` when it was never set but returns `[]` after a reinstall that explicitly sent an empty array; the emulator omits it whenever no keys are configured.
- **Role permissions are enforced only with `CONTA_LOCAL_STRICT_AUTH=true`**, which also restricts the token endpoint to the configured credentials. The checker maps each route to the permission catalogue's `apiName` and action (HTTP POST is `CREATE`, GET `READ`, PUT/PATCH `UPDATE`, DELETE `DELETE`, with single-action catalogue entries such as cancel-instance overriding the method) and requires a granting role; the account owner and `admin` roles bypass it. A permission with tag `resources` on a role whose `accessAllResources` is false is applied to operations on a concrete instance, image, object storage, private network, VIP, firewall or DNS zone: the resource must carry one of those tags. **List and create responses are not filtered by tags**, so those routes are allowed by any granting permission.
- **The console's S3 writes go through the gateway's SigV4 API**: uploads are buffered up to 64 MB, bucket deletion requires an empty bucket, and object keys are encoded exactly as signed.
- **Domains and handles are metadata only.** Handles referenced by a domain must exist, and a handle in use cannot be deleted, but no registrar is contacted and no DNS zone is created. Uppercase domain names are normalised to lowercase.
- **VIPs are metadata only**: the seeded documentation-range address is not added to the container's network namespace.
- **Troubleshooting checks run synchronously** while the real agent queues them, so a `POST` already returns a terminal `status`. Checks inspect the emulated instance state (status, snapshots, firewall assignment) rather than pinging the guest, and remedies are recorded without restarting or detaching anything. Cancelling a finished check still returns `200` with `cancelled`.
- **Object-storage usage totals are gateway-wide** (bucket and object sizes read with SigV4) because s3gw is a single endpoint, not one gateway per region; they are `0` when the gateway is unreachable.


## Compatibility with official clients

Checked against `cntb` 1.7 and the Terraform provider `contabo/contabo` 0.1.44 (run via OpenTofu 1.13).

Provider and CLI configuration is in [Point your clients here](#point-your-clients-here).

| Flow | Result |
|---|---|
| `cntb` create/get/list/update, actions, reinstall, tags, secrets, snapshots, private networks | works |
| Terraform apply (instance, tag, secret, snapshot, private network + assignment), re-plan without drift, in-place update, reinstall via image change | works |
| Destroy of tag / snapshot / private network / assignment | works |
| All 78 operations that `cntb` 1.7's source calls are implemented (checked by mapping its API calls to the spec and the coverage list); the object-storage metadata API and local S3 gateway are additional | yes |
| `cntb` firewalls (create, rules, assign/unassign, update, delete), roles, users (create, update, resetPassword, delete), `get permissions` | works |
| Terraform `contabo_firewall` incl. `instance_ids` attach/detach, rename, status change, no drift, destroy | works |
| `cntb history` for tags, secrets, instances, firewalls (the `/audits` endpoints) | works |
| `cntb history users` / `history roles` | **prints nothing: `cntb` bug** (cntb 1.7, `cmd/users/history.go`, `cmd/roles/history.go` marshal the whole response instead of `resp.Data`, so its own array decode is empty). `history users --userId` is also never applied. The emulator's response matches the spec; use `curl` or `-o json` on the API directly |
| **Cancel instance** (`cntb cancel instance`, `terraform destroy` of `contabo_instance`) | **fails client-side** |

Notes:

- Private networking and backup are add-ons on instances; `POST /v1/compute/instances/{id}/upgrade` accepts `privateNetworking` / `backup` and returns `409` when the instance already owns one, like the live API. An `offerId` returns `501`: the live API accepts the field and returns an upgrade envelope, but the emulator does not implement product resizes. Add-on ids in this emulator are placeholders.
- **Live private-network artefacts.** On a real VPS, the private interface also carries a kernel-generated IPv6 link-local address (`fe80::…/64`, EUI-64 derived from its MAC) and systemd-resolved lists the same public DNS servers on both `eth0` and `eth1`, because netplan writes them under both links. Neither is part of the private-network product: the network is IPv4-only (`privateIpConfig` exposes only `v4`, `eth1` receives no RA or global IPv6 and has no default route), and the duplicated resolvers are the same public servers, still used via `eth0`. The emulator's private interface has neither: Docker's container network disables IPv6 and guests use Docker's resolver. Both differences are cosmetic and invisible to `cntb` and Terraform.
- Snapshot slots follow the plan, as in the live API: Cloud VPS 4 has one, 6 has two, 8-18 have three, Performance/Plus plans have five, and Storage VPS/VDS have none. Creating a snapshot when the slots are full returns `402` with `Total snapshots exceed the total max limit of N snapshots`; names are 1-30 characters using letters, numbers, spaces and dashes; snapshots auto-delete after 30 days.
- `POST /v1/compute/instances/{id}/regionChange` updates the instance's `region`, `regionName` and `dataCenter` immediately rather than scheduling an asynchronous CMS migration.
- DNS zones and records follow the documented API and the expectations of the community `hayone1/contabo` provider: names are relative to the zone (apex is empty or `@`), type-specific fields are `null` elsewhere, and a new zone is seeded with `ns1`/`ns2`/`ns3.contalocal.internal` so `name_servers` is populated. The official `contabo/contabo` v0.1.44 provider has no DNS-zone resource.
- The object-storage API follows the documented shapes and the community `hayone1/contabo` `contabo_object_storage` resource (create/read/resize/rename/cancel). The S3 data plane is the separate s3gw gateway described above.
- Real clients were exercised after the last additions: `cntb` 1.7 instances/actions/add-ons, object storage/credentials/buckets/objects, and OpenTofu 1.13 + `hayone1/contabo` 0.3.4 DNS zones/records, object storage, bucket, update and no-drift plan. `cntb create object` is broken client-side (it swaps `FPutObject` arguments), and `terraform destroy` of an object storage needs the same cancel-body workaround as instances.
- Access tokens are signed with a key derived from the configured credentials, so clients' cached tokens stay valid across emulator restarts.
- `rootPassword: 0` and `sshKeys: [0]` mean "not set" (the Terraform provider sends them when no secret is configured).
- `cntb` 1.7 still sends Ubuntu 20.04 (`db1409d2-…`) by default, but the real API returns 404 for that image. The emulator now matches the real API and rejects it too, so `cntb create instance` needs an explicit `--imageId` from the 48-image catalog. `GET /v1/compute/images` matches the real list.
- **Known limitation (confirmed client bugs):** `cntb cancel instance` and `terraform destroy` of `contabo_instance` fail before any request is sent. The generated client rejects a missing `cancelInstanceRequest` (the spec marks the cancel body as required), and neither caller sets it: `cmd/instances/cancel.go` in cntb 1.7 and `resourceInstanceDelete` in `contabo/resource_instance.go` of provider v0.1.44 call `CancelInstance(...).XRequestId(...).Execute()` with no body. Nothing the emulator returns can change that. It implements `POST /v1/compute/instances/{id}/cancel` (covered by Go tests). Workaround to remove an instance, then `terraform state rm contabo_instance.x`:

```bash
curl -X DELETE http://localhost:4580/_contalocal/instances/<instanceId>
```

## Configuration (environment)

| Variable | Default | Meaning |
|---|---|---|
| `CONTA_LOCAL_ADDR` | `:4580` | listen address |
| `CONTA_LOCAL_STORE` | `memory` (`sqlite` in the image) | `memory` or `sqlite` |
| `CONTA_LOCAL_DATA_DIR` | `./data` (`/data` in the image) | SQLite directory |
| `CONTA_LOCAL_SERVICES` | all | comma list, e.g. `tags,secrets,images,instances,dns` |
| `CONTA_LOCAL_RUNTIME` | `auto` | `auto`, `docker` (fail if no engine) or `noop` |
| `CONTA_LOCAL_GUEST_RUNTIME` | `container` | default guest runtime: `container` (lightweight) or `systemd` (privileged cloud guest); per-instance override with the `guestRuntime` create/reinstall field |
| `CONTA_LOCAL_FIREWALL_MODE` | `host` | firewall data plane: `host` (network-level nftables helper outside the guest), `guest` (in-guest iptables/ip6tables) or `auto` (host with guest fallback) |
| `CONTA_LOCAL_PRIVATE_POOL` | `10.0.0.0/8` | address space for private networks, split into /22 blocks; set `198.19.0.0/16` to avoid collisions with local 10.x networks |
| `CONTA_LOCAL_PRIVATE_LIFECYCLE` | `contabo` | `contabo` reports `reinstall` for the first network and `ok` for additional ones, with the NIC pending until the restart/reinstall; `live` attaches immediately |
| `CONTA_LOCAL_STRICT_ADDONS` | `true` | require the `privateNetworking` add-on before joining a private network; set `false` for one-shot labs |
| `CONTA_LOCAL_DOCKER_HOST` | discovered | engine endpoint, `unix://...` or `tcp://...` |
| `CONTA_LOCAL_BIND_ADDR` | `127.0.0.1` | host interface for instance SSH and published ports |
| `CONTA_LOCAL_PUBLISH_PORTS` | empty | TCP ports to publish: `80,443` (random host ports) or `80:8080,443:8443` (fixed) |
| `CONTA_LOCAL_INSTANCE_DOMAIN` | `contalocal.internal` | suffix for instance FQDNs in PTRs, cloud-init and DNS, e.g. `example.test` |
| `CONTA_LOCAL_DNS_ADDR` | `127.0.0.1:15353` | UDP/TCP address for the DNS server; empty disables it |
| `CONTA_LOCAL_EDGE_ADDR` | `127.0.0.1:8080` | HTTP edge proxy address; empty disables it |
| `CONTA_LOCAL_EDGE_HOST` | `server.localhost` | hostname suffix routed by the edge proxy |
| `CONTA_LOCAL_EDGE_PORT` | `80` | container port the edge proxy forwards to |
| `CONTA_LOCAL_S3_URL` | `https://127.0.0.1:7481` | S3 endpoint returned by the object-storage API and used by host tools |
| `CONTA_LOCAL_S3_INTERNAL_URL` | `https://host.docker.internal:7481` | S3 endpoint injected into instances |
| `CONTA_LOCAL_S3_ACCESS_KEY` / `_SECRET_KEY` | `test` / `test` | local S3 gateway credentials injected into guests |
| `CONTA_LOCAL_S3_TENANT_ID` | derived from customer id | `s3TenantId` shown by the object-storage API |
| `CONTA_LOCAL_S3_CA` | `certs/ca.crt` | local CA injected into guests for the HTTPS S3 gateway; empty disables it |
| `CONTA_LOCAL_LATENCY` | `1s` | delay between instance state transitions (`0` = instant/synchronous, handy in tests) |
| `CONTA_LOCAL_IMAGE_QUOTA_MB` | `25600` | custom-image quota reported by `GET /v1/compute/images/stats` (25 GB) |
| `CONTA_LOCAL_RESOURCE_LIMITS` | `true` | apply the product CPU/RAM as Docker limits; `false` uses the engine without reserving them |
| `CONTA_LOCAL_MACVLAN_PARENT` | `eth0` | engine interface used as the macvlan parent for private networks |
| `CONTA_LOCAL_TENANT_ID` / `_CUSTOMER_ID` | `DE` / `12345678` | identity in responses |
| `CONTA_LOCAL_STRICT_AUTH` | `false` | require the configured `_CLIENT_ID/_CLIENT_SECRET/_API_USER/_API_PASSWORD`, and enforce role permissions on every API call |

Admin endpoints: `GET /_contalocal/health`, `GET /_contalocal/coverage`, `POST /_contalocal/reset`.

## Labs

[`labs/`](labs/) holds complete Terraform/OpenTofu environments that run on the
emulator the way they would run on the real provider. They are plain
configurations with no committed provider binaries, lock files or state, so
`tofu init` works on any OS and CPU architecture.

- [`labs/single-vps`](labs/single-vps/) - one guest on the default container
  runtime: nginx from cloud-init plus an enforced firewall. Start here.
- [`labs/coolify`](labs/coolify/) - Coolify + Traefik on one systemd guest,
  PostgreSQL on another, joined by an enforced private network and firewall.

## Roadmap

Coverage is tracked live at `GET /_contalocal/coverage`. Planned, in rough order:

- filtering list responses by tag scope (concrete-resource operations are already scoped)
- multipart and >64 MB uploads in the console (use `aws s3`/`rclone` today)
- Windows images (no container mapping yet)
- refreshing the pinned spec fixture (`internal/server/spec_routes.json`) when upstream adds operations

## Development

```bash
make test     # go vet + go test (unit tests use a fake Docker daemon)
CONTA_LOCAL_INTEGRATION=1 go test ./internal/runtime/docker -run Integration -v   # against a real engine
make docker   # build the image
```

The official OpenAPI spec is deliberately **not** vendored in this repo until its licence/terms have been reviewed.

## Contributing

Contributions are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md) for the
development setup, the test matrix and the rules for keeping the emulation
faithful. Participation is covered by the
[Code of Conduct](CODE_OF_CONDUCT.md), and security issues should follow
[SECURITY.md](SECURITY.md) rather than a public issue. Bugs and feature requests
go to [GitHub issues](https://github.com/stefansaftic/contalocal/issues).

## License

[Apache License 2.0](LICENSE). Copyright 2026 Stefan Saftic; see [NOTICE](NOTICE).

## Trademarks

ContaLocal is an independent open-source project. It is **not affiliated with, endorsed by, or sponsored by Contabo GmbH**.

"Contabo" is a trademark of its owner. The name appears in this documentation only to identify the API and the official tooling that the emulator is compatible with (nominative use); no logo or brand assets are included. All other product names are trademarks of their respective owners.
