FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir /data && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/contalocal ./cmd/contalocal

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/contalocal /contalocal
# empty data dir owned by the nonroot user so a fresh named volume is writable
COPY --from=build --chown=65532:65532 /data /data
ENV CONTA_LOCAL_ADDR=:4580 CONTA_LOCAL_STORE=sqlite CONTA_LOCAL_DATA_DIR=/data CONTA_LOCAL_DNS_ADDR=:15353 CONTA_LOCAL_EDGE_ADDR=:8080
EXPOSE 4580 8080 15353/udp 15353/tcp
VOLUME /data
ENTRYPOINT ["/contalocal"]
