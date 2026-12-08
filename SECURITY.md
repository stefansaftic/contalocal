# Security policy

## Supported versions

ContaLocal is developed on `main`. Fixes land there first; tagged releases (if
any) receive fixes for the latest minor version.

## Reporting a vulnerability

Please **do not open a public issue**. Report privately through either:

- GitHub's "Report a vulnerability" (Security → Advisories) on
  <https://github.com/stefansaftic/contalocal>, or
- email to <stefan.saftic@gmail.com> with a subject starting `ContaLocal security`.

Include the version or commit, the affected component, reproduction steps and,
if you have one, a suggested fix. You will get an acknowledgement as soon as
possible; please allow reasonable time to investigate before public disclosure.

## Scope

ContaLocal is a local emulator, but it is not a sandbox and is not hardened for
untrusted networks:

- It accepts any OAuth credentials by default (`CONTA_LOCAL_STRICT_AUTH=false`),
  like other local emulators. Do not expose it to the internet.
- The Docker runtime runs guests with real privileges, and the systemd guest
  runtime uses privileged containers with Docker-in-Docker. Treat guests as
  code running on your machine.
- The S3 gateway (s3gw) uses fixed development credentials and a local CA.
- Instance SSH ports are published on `127.0.0.1` by default.

Reports about these documented design decisions are welcome, but they are not
treated as vulnerabilities unless the documentation is wrong or the behaviour
is worse than documented. Issues that do matter: path traversal or command
injection through API input, leaking host credentials or files into guests,
authentication bypass when `CONTA_LOCAL_STRICT_AUTH=true`, and cross-instance
isolation failures that the README claims to provide.
