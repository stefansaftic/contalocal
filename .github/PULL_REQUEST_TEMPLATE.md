## What changed

<!-- One or two sentences. Keep it user-facing. -->

## How it was tested

- [ ] `make test`
- [ ] `CONTA_LOCAL_INTEGRATION=1 go test ./internal/runtime/docker -run Integration -v` (when touching the runtime)
- [ ] `tofu fmt -check -recursive labs` and `tofu validate` in the affected lab

## API parity

<!-- Does this change a response, status code or error body? Link the real API
     documentation. If the emulator deliberately differs, is it documented in
     the README? -->

## Checklist

- [ ] No credentials, state files or provider binaries are included.
- [ ] New behaviour has tests.
- [ ] `gofmt`/`tofu fmt` clean, and the README/docs are updated when behaviour changes.
