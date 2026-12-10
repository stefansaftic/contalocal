.PHONY: build test run docker up certs s3 fmt fmt-check vet ci smoke integration labs-fmt

build:
	go build -o bin/contalocal ./cmd/contalocal

fmt:
	gofmt -w ./cmd ./internal

fmt-check:
	@unformatted=$$(gofmt -l ./cmd ./internal); \
	if [ -n "$$unformatted" ]; then echo "gofmt needed:"; echo "$$unformatted"; exit 1; fi

vet:
	go vet ./...

test:
	go vet ./... && go test ./...

# End-to-end smoke: API, RBAC, console assets and S3 when a gateway is up.
smoke: build
	./scripts/smoke.sh

# What CI runs on every push and pull request.
ci: fmt-check vet test labs-fmt

# Real-engine suite: builds guest images and boots them (needs a container engine).
integration:
	CONTA_LOCAL_INTEGRATION=1 go test ./internal/runtime/docker -run Integration -v

labs-fmt:
	@command -v tofu >/dev/null 2>&1 || { echo "tofu not installed, skipping lab formatting"; exit 0; }
	tofu fmt -check -recursive labs

run:
	go run ./cmd/contalocal

docker:
	docker build -t contalocal:dev .

certs:
	./scripts/gen-certs.sh certs

up: certs
	docker compose up --build

# Start the local Ceph RGW (s3gw) used by the object-storage API. The HTTPS
# endpoint (7481) is what cntb and the Terraform provider expect.
s3: certs
	docker run --rm --name contalocal-s3gw --platform linux/amd64 \
		-p 7480:7480 -p 7481:7481 \
		-v contalocal-s3gw:/data -v "$(CURDIR)/certs:/certs:ro" \
		quay.io/s3gw/s3gw:latest --no-telemetry \
		--cert /certs/server.crt /certs/server.key
