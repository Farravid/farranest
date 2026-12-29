#!/bin/sh
# Creates a CA of its own in ./my-ca.crt and a certificate for the example.com
# names in $E2E_WORK/certs, and makes the runner and Farranest trust the CA
# with the commands of reverse-proxy.md.
set -eu
. .github/e2e/lib.sh
h='## Certificates from your own CA'
certs=$E2E_WORK/certs
mkdir -p "$certs"
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 2 -subj "/CN=E2E CA" \
  -keyout "$E2E_WORK/ca.key" -out my-ca.crt 2>/dev/null
san=
for n in farranest status whoami whoami-private whoami-labels whoami-labels-private registry; do
  san=$san,DNS:$n.example.com
done
openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -subj "/CN=farranest.example.com" \
  -addext "subjectAltName=${san#,}" -keyout "$certs/tls.key" -out "$E2E_WORK/tls.csr" 2>/dev/null
openssl x509 -req -in "$E2E_WORK/tls.csr" -CA my-ca.crt -CAkey "$E2E_WORK/ca.key" -days 2 \
  -copy_extensions copy -out "$certs/tls.crt" 2>/dev/null
chmod a+rx "$certs"
chmod a+r my-ca.crt "$certs"/*

doc reverse-proxy "$h" 2 >"$E2E_WORK/trust.sh"
sh -e "$E2E_WORK/trust.sh"
{
  printf 'services:\n  farranest:\n'
  doc reverse-proxy "$h" 1
} >"$E2E_WORK/compose.d/20-ca.yml"
