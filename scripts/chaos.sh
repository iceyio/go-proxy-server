#!/usr/bin/env bash
set -euo pipefail

PROXY_URL="${PROXY_URL:-http://127.0.0.1:8080}"
ADMIN_URL="${ADMIN_URL:-http://127.0.0.1:9090}"

echo "Checking proxy admin health at ${ADMIN_URL}/healthz..."
curl -sf "${ADMIN_URL}/healthz" >/dev/null

load_pid=""
cleanup() {
  if [[ -n "${load_pid}" ]]; then
    kill "${load_pid}" 2>/dev/null || true
    wait "${load_pid}" 2>/dev/null || true
  fi
}
trap cleanup EXIT

echo "Starting background traffic loop against ${PROXY_URL}/api/hello..."
(
  while true; do
    curl -s -o /dev/null "${PROXY_URL}/api/hello" || true
    sleep 0.1
  done
) &
load_pid=$!

sleep 2
echo "Stopping backend-1..."
docker compose stop backend-1

echo "Waiting for active/passive ejection..."
sleep 6
echo "Routes snapshot during outage:"
curl -s "${ADMIN_URL}/routes"
echo

echo "Restarting backend-1..."
docker compose start backend-1

echo "Waiting for recovery..."
sleep 6
echo "Routes snapshot after recovery:"
curl -s "${ADMIN_URL}/routes"
echo
