#!/usr/bin/env bash
# Creates a throwaway CA and a server certificate for the lab databases.
# Usage: lab-certs.sh <directory>. Does nothing while the certificate is valid.
set -euo pipefail
dir=$1
umask 077
mkdir -p "$dir"
if openssl x509 -checkend 86400 -noout -in "$dir/server.crt" >/dev/null 2>&1; then exit 0; fi

openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 365 \
  -subj "/CN=DBShift lab CA" -keyout "$dir/ca.key" -out "$dir/ca.crt" 2>/dev/null
openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
  -subj "/CN=DBShift lab database" -keyout "$dir/server.key" -out "$dir/server.csr" 2>/dev/null
openssl x509 -req -in "$dir/server.csr" -CA "$dir/ca.crt" -CAkey "$dir/ca.key" -days 365 \
  -extfile <(printf 'subjectAltName=IP:127.0.0.1\nbasicConstraints=CA:FALSE\n') -out "$dir/server.crt" 2>/dev/null
