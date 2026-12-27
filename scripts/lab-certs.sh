#!/usr/bin/env bash
# Creates throwaway certificates for the lab: one CA for the databases, and
# another for dbshift-agent and the control plane.
# Usage: lab-certs.sh <database directory> <agent directory>
# Keeps an existing CA, so that connections which trust it keep working.
set -euo pipefail
tls=$1
agent=$2
umask 077
mkdir -p "$tls" "$agent/agent" "$agent/control-plane"

valid() { openssl x509 -checkend 86400 -noout -in "$1" >/dev/null 2>&1; }

ca() { # directory, name
  valid "$1/ca.crt" && return
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 365 \
    -subj "/CN=$2" -keyout "$1/ca.key" -out "$1/ca.crt" 2>/dev/null
}
issue() { # CA directory, file without extension, name, extensions
  openssl req -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes \
    -subj "/CN=$3" -keyout "$2.key" -out "$2.csr" 2>/dev/null
  openssl x509 -req -in "$2.csr" -CA "$1/ca.crt" -CAkey "$1/ca.key" -days 365 \
    -extfile <(printf 'basicConstraints=CA:FALSE\n%b' "$4") -out "$2.crt" 2>/dev/null
}

ca "$tls" "DBShift lab CA"
# A target reaches a source by its name in the lab network.
if ! valid "$tls/server.crt" || ! openssl x509 -noout -ext subjectAltName -in "$tls/server.crt" | grep -q lab-19; then
  issue "$tls" "$tls/server" "DBShift lab database" 'subjectAltName=IP:127.0.0.1,DNS:lab-source,DNS:lab-15,DNS:lab-16,DNS:lab-17,DNS:lab-19\n'
fi

# What a pool shows to applications that connect to the gateway.
valid "$tls/pool.crt" || issue "$tls" "$tls/pool" "DBShift lab pool" 'subjectAltName=IP:127.0.0.1\n'

ca "$agent" "DBShift lab agent CA"
if ! valid "$agent/agent/agent.crt"; then
  # Without clientAuth, an agent cannot command another agent.
  issue "$agent" "$agent/agent/agent" "DBShift lab agent" 'subjectAltName=IP:127.0.0.1\nextendedKeyUsage=serverAuth\n'
fi
if ! valid "$agent/control-plane/client.crt"; then
  issue "$agent" "$agent/control-plane/client" "DBShift control plane" 'extendedKeyUsage=clientAuth\n'
fi
cp "$agent/ca.crt" "$agent/agent/ca.crt"
