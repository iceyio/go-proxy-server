#!/usr/bin/env bash
set -euo pipefail

echo "Running Go benchmarks (proxy + admin CBOR/JSON)..."
go test -bench=. -benchmem ./internal/proxy ./internal/admin

echo
echo "For live HTTP load testing against a running proxy on :8080, run one of:"
echo "  hey -n 50000 -c 64 http://127.0.0.1:8080/api/hello"
echo "  oha -n 50000 -c 64 http://127.0.0.1:8080/api/hello"
