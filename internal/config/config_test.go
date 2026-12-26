package config

import (
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name    string
		yaml    string
		wantErr string
		check   func(t *testing.T, cfg *Config)
	}{
		{
			name: "applies defaults",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
`,
			check: func(t *testing.T, cfg *Config) {
				if cfg.Listen != DefaultListen {
					t.Fatalf("Listen = %q, want %q", cfg.Listen, DefaultListen)
				}
				if cfg.ReadHeaderTimeout.Duration != DefaultReadHeaderTimeout {
					t.Fatalf("ReadHeaderTimeout = %v, want %v", cfg.ReadHeaderTimeout.Duration, DefaultReadHeaderTimeout)
				}
				if cfg.IdleTimeout.Duration != DefaultIdleTimeout {
					t.Fatalf("IdleTimeout = %v, want %v", cfg.IdleTimeout.Duration, DefaultIdleTimeout)
				}
				r := cfg.Routes[0]
				if r.Timeout.Duration != DefaultRouteTimeout {
					t.Fatalf("Timeout = %v, want %v", r.Timeout.Duration, DefaultRouteTimeout)
				}
				if r.Balancer != DefaultBalancer {
					t.Fatalf("Balancer = %q, want %q", r.Balancer, DefaultBalancer)
				}
			},
		},
		{
			name: "parses full valid config",
			yaml: `
listen: ":8443"
admin_listen: ":9090"
read_header_timeout: "2s"
idle_timeout: "30s"
routes:
  - path_prefix: "/api"
    strip_prefix: true
    timeout: "750ms"
    balancer: "round_robin"
    backends:
      - "http://backend-1:9001"
      - "https://backend-2:9443"
`,
			check: func(t *testing.T, cfg *Config) {
				if cfg.Listen != ":8443" || cfg.AdminListen != ":9090" {
					t.Fatalf("unexpected listen addresses: %+v", cfg)
				}
				if cfg.ReadHeaderTimeout.Duration != 2*time.Second {
					t.Fatalf("ReadHeaderTimeout = %v, want 2s", cfg.ReadHeaderTimeout.Duration)
				}
				if cfg.IdleTimeout.Duration != 30*time.Second {
					t.Fatalf("IdleTimeout = %v, want 30s", cfg.IdleTimeout.Duration)
				}
				r := cfg.Routes[0]
				if !r.StripPrefix || r.Timeout.Duration != 750*time.Millisecond || len(r.Backends) != 2 {
					t.Fatalf("unexpected route: %+v", r)
				}
			},
		},
		{
			name: "parses least_conn balancer",
			yaml: `
routes:
  - path_prefix: "/api"
    balancer: "least_conn"
    backends:
      - "http://127.0.0.1:9001"
`,
			check: func(t *testing.T, cfg *Config) {
				if cfg.Routes[0].Balancer != BalancerLeastConn {
					t.Fatalf("Balancer = %q, want %q", cfg.Routes[0].Balancer, BalancerLeastConn)
				}
			},
		},
		{
			name:    "invalid yaml",
			yaml:    "routes: [invalid",
			wantErr: "parse yaml",
		},
		{
			name: "invalid duration",
			yaml: `
routes:
  - path_prefix: "/api"
    timeout: "notaduration"
    backends:
      - "http://127.0.0.1:9001"
`,
			wantErr: "invalid duration",
		},
		{
			name:    "missing routes",
			yaml:    `listen: ":8080"`,
			wantErr: "at least one route",
		},
		{
			name: "prefix without leading slash",
			yaml: `
routes:
  - path_prefix: "api"
    backends:
      - "http://127.0.0.1:9001"
`,
			wantErr: "must start with '/'",
		},
		{
			name: "duplicate prefixes",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9002"
`,
			wantErr: "duplicate path_prefix",
		},
		{
			name: "empty backends",
			yaml: `
routes:
  - path_prefix: "/api"
    backends: []
`,
			wantErr: "at least one backend",
		},
		{
			name: "bad backend scheme",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "ftp://127.0.0.1:21"
`,
			wantErr: "must use http or https",
		},
		{
			name: "backend missing host",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http:///missing-host"
`,
			wantErr: "must use http or https",
		},
		{
			name: "negative timeout",
			yaml: `
routes:
  - path_prefix: "/api"
    timeout: "-1s"
    backends:
      - "http://127.0.0.1:9001"
`,
			wantErr: "timeout must not be negative",
		},
		{
			name: "unknown balancer",
			yaml: `
routes:
  - path_prefix: "/api"
    balancer: "random"
    backends:
      - "http://127.0.0.1:9001"
`,
			wantErr: "unsupported balancer",
		},
		{
			name: "unknown top-level field",
			yaml: `
unknown_key: true
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
`,
			wantErr: "parse yaml",
		},
		{
			name: "unknown route field",
			yaml: `
routes:
  - path_prefix: "/api"
    strip_prefixes: true
    backends:
      - "http://127.0.0.1:9001"
`,
			wantErr: "parse yaml",
		},
		{
			name: "duplicate prefix with trailing slash",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
  - path_prefix: "/api/"
    backends:
      - "http://127.0.0.1:9002"
`,
			wantErr: "duplicate path_prefix",
		},
		{
			name:    "empty yaml",
			yaml:    "",
			wantErr: "at least one route",
		},
		{
			name: "health_check applies defaults",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    health_check:
      path: "/health"
`,
			check: func(t *testing.T, cfg *Config) {
				hc := cfg.Routes[0].HealthCheck
				if hc == nil {
					t.Fatal("expected HealthCheck to be non-nil")
				}
				if hc.Path != "/health" {
					t.Fatalf("Path = %q, want /health", hc.Path)
				}
				if hc.Interval.Duration != DefaultHealthCheckInterval {
					t.Fatalf("Interval = %v, want %v", hc.Interval.Duration, DefaultHealthCheckInterval)
				}
				if hc.Timeout.Duration != DefaultHealthCheckTimeout {
					t.Fatalf("Timeout = %v, want %v", hc.Timeout.Duration, DefaultHealthCheckTimeout)
				}
				if hc.UnhealthyThreshold != DefaultHealthCheckUnhealthyThreshold {
					t.Fatalf("UnhealthyThreshold = %d, want %d", hc.UnhealthyThreshold, DefaultHealthCheckUnhealthyThreshold)
				}
				if hc.HealthyThreshold != DefaultHealthCheckHealthyThreshold {
					t.Fatalf("HealthyThreshold = %d, want %d", hc.HealthyThreshold, DefaultHealthCheckHealthyThreshold)
				}
			},
		},
		{
			name: "health_check parses full config",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    health_check:
      path: "/readyz"
      interval: "10s"
      timeout: "3s"
      unhealthy_threshold: 5
      healthy_threshold: 4
`,
			check: func(t *testing.T, cfg *Config) {
				hc := cfg.Routes[0].HealthCheck
				if hc == nil || hc.Path != "/readyz" || hc.Interval.Duration != 10*time.Second ||
					hc.Timeout.Duration != 3*time.Second || hc.UnhealthyThreshold != 5 || hc.HealthyThreshold != 4 {
					t.Fatalf("unexpected HealthCheck: %+v", hc)
				}
			},
		},
		{
			name: "health_check missing path",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    health_check:
      interval: "5s"
`,
			wantErr: "health_check.path",
		},
		{
			name: "health_check path without leading slash",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    health_check:
      path: "health"
`,
			wantErr: "health_check.path",
		},
		{
			name: "health_check negative interval",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    health_check:
      path: "/health"
      interval: "-1s"
`,
			wantErr: "health_check.interval",
		},
		{
			name: "health_check timeout exceeds interval",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    health_check:
      path: "/health"
      interval: "2s"
      timeout: "3s"
`,
			wantErr: "health_check.timeout must not exceed interval",
		},
		{
			name: "health_check negative threshold",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    health_check:
      path: "/health"
      unhealthy_threshold: -1
`,
			wantErr: "health_check.unhealthy_threshold",
		},
		{
			name: "retry applies defaults",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    retry: {}
`,
			check: func(t *testing.T, cfg *Config) {
				rt := cfg.Routes[0].Retry
				if rt == nil {
					t.Fatal("expected Retry to be non-nil")
				}
				if rt.MaxAttempts != DefaultRetryMaxAttempts {
					t.Fatalf("MaxAttempts = %d, want %d", rt.MaxAttempts, DefaultRetryMaxAttempts)
				}
				if rt.Backoff.Duration != DefaultRetryBackoff {
					t.Fatalf("Backoff = %v, want %v", rt.Backoff.Duration, DefaultRetryBackoff)
				}
			},
		},
		{
			name: "retry parses full config",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    retry:
      max_attempts: 3
      backoff: "25ms"
`,
			check: func(t *testing.T, cfg *Config) {
				rt := cfg.Routes[0].Retry
				if rt == nil || rt.MaxAttempts != 3 || rt.Backoff.Duration != 25*time.Millisecond {
					t.Fatalf("unexpected Retry: %+v", rt)
				}
			},
		},
		{
			name: "retry invalid max_attempts",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    retry:
      max_attempts: -1
`,
			wantErr: "retry.max_attempts",
		},
		{
			name: "retry negative backoff",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    retry:
      backoff: "-10ms"
`,
			wantErr: "retry.backoff",
		},
		{
			name: "circuit_breaker applies defaults",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    circuit_breaker: {}
`,
			check: func(t *testing.T, cfg *Config) {
				cb := cfg.Routes[0].CircuitBreaker
				if cb == nil {
					t.Fatal("expected CircuitBreaker to be non-nil")
				}
				if cb.FailureThreshold != DefaultCircuitFailureThreshold {
					t.Fatalf("FailureThreshold = %d, want %d", cb.FailureThreshold, DefaultCircuitFailureThreshold)
				}
				if cb.OpenTimeout.Duration != DefaultCircuitOpenTimeout {
					t.Fatalf("OpenTimeout = %v, want %v", cb.OpenTimeout.Duration, DefaultCircuitOpenTimeout)
				}
				if cb.HalfOpenMaxReqs != DefaultCircuitHalfOpenMaxReqs {
					t.Fatalf("HalfOpenMaxReqs = %d, want %d", cb.HalfOpenMaxReqs, DefaultCircuitHalfOpenMaxReqs)
				}
			},
		},
		{
			name: "circuit_breaker parses full config",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    circuit_breaker:
      failure_threshold: 4
      open_timeout: "30s"
      half_open_max_reqs: 2
`,
			check: func(t *testing.T, cfg *Config) {
				cb := cfg.Routes[0].CircuitBreaker
				if cb == nil || cb.FailureThreshold != 4 || cb.OpenTimeout.Duration != 30*time.Second || cb.HalfOpenMaxReqs != 2 {
					t.Fatalf("unexpected CircuitBreaker: %+v", cb)
				}
			},
		},
		{
			name: "circuit_breaker invalid failure_threshold",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    circuit_breaker:
      failure_threshold: -1
`,
			wantErr: "circuit_breaker.failure_threshold",
		},
		{
			name: "circuit_breaker negative open_timeout",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    circuit_breaker:
      open_timeout: "-1s"
`,
			wantErr: "circuit_breaker.open_timeout",
		},
		{
			name: "circuit_breaker invalid half_open_max_reqs",
			yaml: `
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
    circuit_breaker:
      half_open_max_reqs: -1
`,
			wantErr: "circuit_breaker.half_open_max_reqs",
		},
		{
			name: "tls parses valid config",
			yaml: `
tls:
  cert_file: "/etc/ssl/cert.pem"
  key_file: "/etc/ssl/key.pem"
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
`,
			check: func(t *testing.T, cfg *Config) {
				if cfg.TLS == nil || cfg.TLS.CertFile != "/etc/ssl/cert.pem" || cfg.TLS.KeyFile != "/etc/ssl/key.pem" {
					t.Fatalf("unexpected TLS config: %+v", cfg.TLS)
				}
			},
		},
		{
			name: "tls missing key_file",
			yaml: `
tls:
  cert_file: "/etc/ssl/cert.pem"
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
`,
			wantErr: "tls.cert_file and tls.key_file are both required",
		},
		{
			name: "tls missing cert_file",
			yaml: `
tls:
  key_file: "/etc/ssl/key.pem"
routes:
  - path_prefix: "/api"
    backends:
      - "http://127.0.0.1:9001"
`,
			wantErr: "tls.cert_file and tls.key_file are both required",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := Parse([]byte(tc.yaml))
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error %q does not contain %q", err.Error(), tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.check != nil {
				tc.check(t, cfg)
			}
		})
	}
}
