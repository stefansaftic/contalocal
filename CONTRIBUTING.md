# Contributing to ContaLocal

Thanks for taking the time to contribute. ContaLocal is an independent,
Apache-2.0 project; by contributing you agree that your contributions are
licensed under the same terms (inbound = outbound).

## Ground rules

- Be respectful. This project follows the [Code of Conduct](CODE_OF_CONDUCT.md).
- Never commit credentials, real API tokens, state files or private keys.
- Keep the emulator faithful to the documented API. If the real API and the
  emulator must differ, say so in the README ("Emulator behaviour that differs
  from the real API") and explain why.
- ContaLocal is not affiliated with the provider it emulates. Keep branding
  neutral: code, defaults and configuration use `contalocal`; only the
  documentation may name the API and its tools, nominatively.

## Development setup

Requirements: Go (version in `go.mod`), and a container engine for the
real-runtime features (Docker Desktop, OrbStack, Colima, Podman...).

```bash
make build          # bin/contalocal
make test           # go vet + unit tests
make run            # start the API on :4580
```

Useful environment variables while developing:

```bash
CONTA_LOCAL_RUNTIME=docker             # real containers (default when an engine is reachable)
CONTA_LOCAL_GUEST_RUNTIME=systemd      # heavyweight systemd guests
CONTA_LOCAL_RESOURCE_LIMITS=false      # do not clamp guests to the engine
CONTA_LOCAL_LOG_LEVEL=debug
```

The full list is in the README's configuration table.

## Tests

- Unit tests use a fake Docker Engine API, so they need no engine:
  `go test ./...`
- The Docker suite runs against a real engine, builds guest images and boots
  them:

  ```bash
  CONTA_LOCAL_INTEGRATION=1 go test ./internal/runtime/docker -run Integration -v
  ```

  It needs network access (the guests install packages) and takes a few
  minutes. CI runs it on pushes to `main` only; please run it locally when you
  touch `internal/runtime`.

## Labs

`labs/` contains complete Terraform/OpenTofu environments that run on the
emulator. Keep them portable:

- do not commit `.terraform/`, `.terraform.lock.hcl`, `*.tfstate` or
  `terraform.tfvars` (all gitignored);
- every lab must pass `tofu fmt -check -recursive` and `tofu validate`;
- document steps the provider cannot automate (for example onboarding wizards).

## Code style

- `gofmt` is mandatory; CI fails on unformatted files.
- Prefer the standard library and the existing packages over new dependencies.
  Any new dependency needs a reason in the pull request.
- Keep packages focused: API handlers under `internal/services/<area>`, runtime
  backends under `internal/runtime/<backend>`.
- Add a test with every behaviour change. Parity details (error bodies, status
  codes, pagination) are part of the contract.

## Commits and pull requests

- Small, focused commits with an imperative subject line
  (`add IPv6 to the guest data plane`).
- In the pull request, describe what changed, how you tested it, and any
  deviation from the real API.
- Reference issues with `Fixes #123` when applicable.
- CI must pass. The Docker integration job is skipped on pull requests by
  design; mention in the PR if you ran it locally.

## Reporting bugs and security issues

- Functional bugs: open an issue with the bug report template. Include the
  client (`cntb`, Terraform provider version, SDK), the request and the
  response.
- Security issues: **do not** open a public issue. Follow
  [SECURITY.md](SECURITY.md).

## Maintainer notes

- The repository logo is `docs/logo.svg`; the console serves the same mark as
  `internal/admin/ui/favicon.svg`.
- The GitHub social preview is `docs/social-preview.png` (1280x640). GitHub has
  no file-based setting for it: upload it under **Settings → Social preview**
  after changing branding.
- Keep `docs/console.png` in step with the console: capture it at 2x and keep
  the seeded demo state (one running instance, a firewall, a network, a DNS
  zone and a tag).
