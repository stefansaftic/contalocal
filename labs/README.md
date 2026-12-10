# ContaLocal labs

Reproducible environments built *on top of* the emulator, the way you would
build them on a real provider. They are ordinary Terraform/OpenTofu
configurations: they talk to the ContaLocal API over HTTP and make no
assumptions about the host OS or CPU architecture.

| Lab | What it shows |
|---|---|
| [`single-vps/`](single-vps/) | One lightweight container guest: hardened nginx (P-384 TLS, key-only P-384 SSH with hybrid PQ key exchange), automatic updates and an enforced firewall |
| [`coolify/`](coolify/) | Two systemd guests: Coolify + Traefik on one, PostgreSQL on the other, joined by an emulated private network and protected by an enforced firewall |

Each lab has its own README with prerequisites, the exact commands and the
manual steps that the real provider also requires (for example the Coolify
onboarding wizard).

Start with [`single-vps/`](single-vps/): it needs nothing beyond plain
`make run` and shows the instance, user-data and firewall building blocks.
The other labs build on the same API but ask for more of the emulator.

## Choosing an image

The labs default to **Ubuntu 24.04 LTS**. It is the LTS that the third-party
installers offered by Contabo target (cPanel, Plesk) and that Coolify's
installer supports, and it has standard support until 2029. **Ubuntu 26.04
LTS** is also in the live catalog and is supported longer (2031), but as of
December 2026 Contabo publishes only the bare image for it, not the cPanel or
Plesk variants. Set `image_id` to exercise either one. Ubuntu 24.04 ships
OpenSSL 3.0, which does not implement ML-KEM; the hybrid TLS group
`X25519MLKEM768` needs OpenSSL 3.5 (Ubuntu 26.04), while the SSH layer can use
a hybrid post-quantum key exchange on both.

The emulator mirrors the live catalog exactly, including images that are past
their upstream end of life. As of December 2026 those are `fedora-42` (EOL
2026-05-27), `fedora-43` (EOL 2026-12-02) and `openSUSE Leap 15.6` (EOL
2026-04-30). This is intentional: clients must see what the real API returns,
and silently dropping images would break requests that still reference them.
Other images have shorter horizons than Ubuntu 24.04: Ubuntu 22.04 and CentOS
Stream 9 are supported into 2027, and Windows Server 2016 reaches the end of
extended support on 2027-01-12. Check the vendor lifecycle before relying on an
image for a long-lived lab.

## Conventions

- Provider binaries, lock files, state and `*.tfvars` are **not** committed.
  Run `tofu init` in the lab directory on your machine; the provider is
  downloaded for your OS and architecture.
- Credentials come from variables or environment (`TF_VAR_*`). Nothing
  secret is checked in.
- The `single-vps` lab assumes the default emulator settings (the lightweight
  `container` guest runtime):

  ```bash
  make run
  ```

  Labs that need a real init system (such as `coolify`) ask for the systemd
  guest runtime instead:

  ```bash
  CONTA_LOCAL_GUEST_RUNTIME=systemd make run
  ```

  A per-instance override (`guestRuntime` in the create body) is an emulator
  extension and is not part of the Terraform provider schema, so the labs use
  the server default.

- The default `CONTA_LOCAL_FIREWALL_MODE=host` enforces the Contabo firewall
  at the network edge, outside the guest. Like the real cloud firewall it does
  not filter private-network traffic. Use
  `CONTA_LOCAL_FIREWALL_MODE=guest` if a lab wants the emulator's OS-level
  iptables chain instead (for private-network isolation or hardening tests).
- The emulator simulates Contabo's private-network lifecycle and paid add-on
  by default. One-shot labs start it with
  `CONTA_LOCAL_PRIVATE_LIFECYCLE=live CONTA_LOCAL_STRICT_ADDONS=false`; drop
  those two settings to exercise the real add-on plus reinstall/restart path.
