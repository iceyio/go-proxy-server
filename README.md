# go-proxy-server

just a simple L7 reverse proxy and load balancer in Go.

## Features

- YAML config with strict parsing, defaults, and validation
- Longest-prefix path routing with optional prefix stripping
- Round-robin and least-connections load balancing
- Shared HTTP transport connection pooling and per-route timeouts
- Active HTTP health checks and passive failure detection
- Retries for idempotent requests and per-backend circuit breaker
- TLS termination and SIGHUP config/cert reload
- Live admin dashboard with CBOR over WebSocket

## Usage

Start the proxy:

```sh
go run ./cmd/proxy -config config.yaml
```

Send SIGHUP `kill -HUP <pid>` to reload routes and TLS certs without dropping active requests.

Test requests through the proxy:

```sh
curl http://localhost:8080/api/hello
curl "http://localhost:8080/api/slow?delay=4s"
```

## Admin

http://localhost:9090/ for the dashboard

```sh
curl http://localhost:9090/healthz
curl http://localhost:9090/routes
curl -H "Accept: application/cbor" http://localhost:9090/routes --output - | xxd
```

## Docker Demo

```sh
docker compose up --build -d
./scripts/chaos.sh
```

## Benchmarks

```sh
./scripts/bench.sh
```

## Configuration

See [config.yaml](config.yaml).
