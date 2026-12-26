# go-proxy-server

Lightweight L7 reverse proxy and load balancer in Go.

## Features

- YAML configuration with strict field checking, defaults, and validation (`internal/config`)
- Path-prefix routing (longest prefix wins, segment-boundary safe) with optional `strip_prefix`
- Shared `http.Transport` connection pool (`MaxIdleConnsPerHost: 128`, `MaxConnsPerHost: 256`)
- Round-robin and least-connections (`round_robin`, `least_conn`) load balancing with active connection tracking
- Active HTTP health checks and passive failure detection with 503 failover
- Safe idempotent retries (`GET`, `HEAD`, `OPTIONS`) and 3-state per-backend circuit breaker
- TLS termination (TLS 1.2+) and zero-downtime `SIGHUP` config and certificate reload
- Per-route timeouts (`504 Gateway Timeout`) and upstream failure handling (`502 Bad Gateway`)
- `X-Forwarded-*` headers via `httputil.ReverseProxy.Rewrite`
- Admin API with JSON and CBOR content negotiation (`Accept: application/cbor`)
- Graceful shutdown on `SIGINT`/`SIGTERM` and structured `slog` logging (`text` or `json`)

## Usage

Start the proxy server:

```sh
go run ./cmd/proxy -config config.yaml
```

Send `SIGHUP` (`kill -HUP <pid>`) to reload routes and TLS certificates without dropping active requests.

Send requests through the proxy:

```sh
curl http://localhost:8080/api/hello
curl http://localhost:8080/api/hello
curl "http://localhost:8080/api/slow?delay=4s"
```

## Configuration

[config.yaml](config.yaml)
