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
