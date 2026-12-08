#!/bin/sh
# Generate a local CA and a server certificate for the S3 gateway (s3gw).
# The certificate is intentionally local-only; do not use it outside this lab.
set -eu

DIR=${1:-certs}
mkdir -p "$DIR"

if [ -f "$DIR/ca.crt" ] && [ -f "$DIR/server.crt" ] && [ -f "$DIR/server.key" ]; then
  echo "certificates already exist in $DIR"
  exit 0
fi

umask 077
openssl genrsa -out "$DIR/ca.key" 2048 >/dev/null 2>&1
openssl req -x509 -new -key "$DIR/ca.key" -sha256 -days 3650 \
  -out "$DIR/ca.crt" -subj "/CN=contalocal local CA" >/dev/null 2>&1

openssl genrsa -out "$DIR/server.key" 2048 >/dev/null 2>&1
openssl req -new -key "$DIR/server.key" -out "$DIR/server.csr" \
  -subj "/CN=localhost" >/dev/null 2>&1

cat >"$DIR/server.ext" <<'EOF'
subjectAltName=DNS:localhost,IP:127.0.0.1,DNS:s3gw,DNS:host.docker.internal,DNS:eu2.s3.contalocal.internal,DNS:sin1.s3.contalocal.internal,DNS:usc1.s3.contalocal.internal
extendedKeyUsage=serverAuth
EOF
openssl x509 -req -in "$DIR/server.csr" -CA "$DIR/ca.crt" -CAkey "$DIR/ca.key" \
  -CAcreateserial -out "$DIR/server.crt" -days 3650 -sha256 \
  -extfile "$DIR/server.ext" >/dev/null 2>&1

rm -f "$DIR/server.csr" "$DIR/server.ext" "$DIR/ca.srl"
chmod 600 "$DIR"/*.key
echo "generated $DIR/ca.crt and $DIR/server.crt"
