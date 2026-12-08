# ContaLocal labs

Reproducible environments built *on top of* the emulator, the way you would
build them on a real provider. They are ordinary Terraform/OpenTofu
configurations: they talk to the ContaLocal API over HTTP and make no
assumptions about the host OS or CPU architecture.

| Lab | What it shows |
|---|---|
| [`coolify/`](coolify/) | Two systemd guests: Coolify + Traefik on one, PostgreSQL on the other, joined by an emulated private network and protected by an enforced firewall |

Each lab has its own README with prerequisites, the exact commands and the
manual steps that the real provider also requires (for example the Coolify
onboarding wizard).

## Conventions

- Provider binaries, lock files, state and `*.tfvars` are **not** committed.
  Run `tofu init` in the lab directory on your machine; the provider is
  downloaded for your OS and architecture.
- Credentials come from variables or environment (`TF_VAR_*`). Nothing
  secret is checked in.
- The labs assume an emulator running locally with the Docker runtime and the
  systemd guest runtime, which is what real VPS workloads need:

  ```bash
  CONTA_LOCAL_GUEST_RUNTIME=systemd make run
  ```

  A per-instance override (`guestRuntime` in the create body) is an emulator
  extension and is not part of the Terraform provider schema, so the labs use
  the server default.
