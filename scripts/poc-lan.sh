#!/usr/bin/env bash
# EXPERIMENTAL: runs the outbound-call POC (meowcaller + browser WebRTC) exposed on
# the network, for testing from another device (e.g. through 10.1.0.1).
#
# Secrets never live in the repo: the Basic Auth line is read from POC_CRED_FILE
# (a line "APP_BASIC_AUTH=user:password") and the TLS pair from POC_TLS_DIR.
# Every default below can be overridden from the environment.
#
#   scripts/poc-lan.sh
#   POC_ICE_IPS=192.168.18.252 scripts/poc-lan.sh
#
# Dashboard (LOCAL TEST ONLY): when POC_UI_HTML points to a built gowa-ui (by default
# the sibling ../gowa-ui/dist/index.html from the internal, unlicensed fork
# marconneves/gowa-ui, branch feat/calls), it is served from POC_UI_DIR with
# auto-update off. Nothing is published and the default stays APP_UI_REPO=
# aldinokemal/gowa-ui; the fork's panel never goes into the image. POC_UI_HTML=none
# serves the upstream dashboard.
#
# Pages (accept the self-signed certificate warning first):
#   pair: https://<ip>:<port>            (device "poc")
#   calls: in the dashboard (chat header / Messaging recipient / Channels & Calls)
set -euo pipefail

POC_CRED_FILE="${POC_CRED_FILE:-$HOME/.cache/crm-analise/poc-cred.txt}"
POC_TLS_DIR="${POC_TLS_DIR:-$HOME/.cache/crm-analise/poc-tls}"
POC_LOG_DIR="${POC_LOG_DIR:-$HOME/.cache/crm-analise/poc-logs}"
POC_HOST="${POC_HOST:-0.0.0.0}"
POC_PORT="${POC_PORT:-3999}"
POC_ICE_IPS="${POC_ICE_IPS:-10.1.0.1}"
POC_ICE_PORT="${POC_ICE_PORT:-3998}"
POC_UI_HTML="${POC_UI_HTML:-$(cd "$(dirname "$0")/../.." && pwd)/gowa-ui/dist/index.html}"
POC_UI_DIR="${POC_UI_DIR:-$HOME/.cache/crm-analise/poc-ui}"

die() { echo "poc-lan: $*" >&2; exit 1; }

[[ -r "$POC_CRED_FILE" ]] || die "credential file not found: $POC_CRED_FILE (line APP_BASIC_AUTH=user:password)"
auth_line="$(grep -m1 '^APP_BASIC_AUTH=' "$POC_CRED_FILE" || true)"
auth="${auth_line#APP_BASIC_AUTH=}"
[[ -n "$auth" && "$auth" == *:* && "${auth%%:*}" != "" && "${auth#*:}" != "" ]] ||
  die "no valid APP_BASIC_AUTH=user:password line in $POC_CRED_FILE"

cert="$POC_TLS_DIR/cert.pem"
key="$POC_TLS_DIR/key.pem"
if [[ ! -r "$cert" || ! -r "$key" ]]; then
  echo "poc-lan: generating a self-signed certificate in $POC_TLS_DIR" >&2
  mkdir -p "$POC_TLS_DIR" && chmod 700 "$POC_TLS_DIR"
  san="DNS:localhost,IP:127.0.0.1"
  IFS=',' read -ra ips <<<"$POC_ICE_IPS"
  for ip in "${ips[@]}"; do san="$san,IP:${ip// /}"; done
  openssl req -x509 -newkey rsa:2048 -nodes -days 30 -subj "/CN=gowa-poc" \
    -addext "subjectAltName=$san" -keyout "$key" -out "$cert" 2>/dev/null
  chmod 600 "$key"
fi

if [[ "$POC_UI_HTML" != "none" && -r "$POC_UI_HTML" ]]; then
  mkdir -p "$POC_UI_DIR"
  cp "$POC_UI_HTML" "$POC_UI_DIR/index.html"
  rm -f "$POC_UI_DIR/meta.json"
  export APP_UI_CACHE_DIR="$POC_UI_DIR" APP_UI_AUTO_UPDATE=false
  echo "poc-lan: dashboard from local build $POC_UI_HTML (test only, auto-update off)" >&2
else
  echo "poc-lan: upstream dashboard (no local gowa-ui build found)" >&2
fi

mkdir -p "$POC_LOG_DIR"
log="$POC_LOG_DIR/gowa-$(date +%Y%m%d-%H%M%S).log"

export APP_BASIC_AUTH="$auth"
export APP_HOST="$POC_HOST"
export APP_PORT="$POC_PORT"
export APP_TLS_CERT_FILE="$cert"
export APP_TLS_KEY_FILE="$key"
export WHATSAPP_CALL_AUDIO=true
export WHATSAPP_CALL_AUDIO_ICE_IPS="$POC_ICE_IPS"
export WHATSAPP_CALL_AUDIO_ICE_PORT="$POC_ICE_PORT"

echo "poc-lan: https://${POC_ICE_IPS%%,*}:$POC_PORT (dashboard: pair, chat, calls)" >&2
echo "poc-lan: browser media on udp/tcp $POC_ICE_PORT, log $log" >&2

cd "$(dirname "$0")/../src"
go run . rest --port="$POC_PORT" 2>&1 | tee "$log"
