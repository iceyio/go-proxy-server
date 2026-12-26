package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

const (
	DefaultListen                        = ":8080"
	DefaultReadHeaderTimeout             = 5 * time.Second
	DefaultIdleTimeout                   = 60 * time.Second
	DefaultRouteTimeout                  = 5 * time.Second
	DefaultHealthCheckInterval           = 5 * time.Second
	DefaultHealthCheckTimeout            = 2 * time.Second
	DefaultHealthCheckUnhealthyThreshold = 3
	DefaultHealthCheckHealthyThreshold   = 2
	DefaultRetryMaxAttempts              = 2
	DefaultRetryBackoff                  = 50 * time.Millisecond
	DefaultCircuitFailureThreshold       = 5
	DefaultCircuitOpenTimeout            = 15 * time.Second
	DefaultCircuitHalfOpenMaxReqs        = 1
	BalancerRoundRobin                   = "round_robin"
	BalancerLeastConn                    = "least_conn"
	DefaultBalancer                      = BalancerRoundRobin
)

// Duration wraps time.Duration so Go duration strings (e.g. "3s", "500ms")
// can be decoded cleanly from YAML.
type Duration struct {
	time.Duration
}

// UnmarshalYAML parses a YAML scalar string into a time.Duration.
func (d *Duration) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.ScalarNode {
		return fmt.Errorf("duration must be a string, got kind %d", value.Kind)
	}
	parsed, err := time.ParseDuration(value.Value)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", value.Value, err)
	}
	d.Duration = parsed
	return nil
}

// TLSConfig configures optional TLS termination on the proxy listener.
type TLSConfig struct {
	CertFile string `yaml:"cert_file"`
	KeyFile  string `yaml:"key_file"`
}

// Config holds the full configuration for go-proxy-server.
type Config struct {
	Listen            string        `yaml:"listen"`
	AdminListen       string        `yaml:"admin_listen"`
	ReadHeaderTimeout Duration      `yaml:"read_header_timeout"`
	IdleTimeout       Duration      `yaml:"idle_timeout"`
	TLS               *TLSConfig    `yaml:"tls"`
	Routes            []RouteConfig `yaml:"routes"`
}

// HealthCheckConfig configures active HTTP probing and passive failure tracking
// for a route's upstream backends.
type HealthCheckConfig struct {
	Path               string   `yaml:"path"`
	Interval           Duration `yaml:"interval"`
	Timeout            Duration `yaml:"timeout"`
	UnhealthyThreshold int      `yaml:"unhealthy_threshold"`
	HealthyThreshold   int      `yaml:"healthy_threshold"`
}

// RetryConfig configures safe retries for idempotent requests.
type RetryConfig struct {
	MaxAttempts int      `yaml:"max_attempts"`
	Backoff     Duration `yaml:"backoff"`
}

// CircuitBreakerConfig configures a 3-state (closed, open, half_open)
// per-backend circuit breaker.
type CircuitBreakerConfig struct {
	FailureThreshold int      `yaml:"failure_threshold"`
	OpenTimeout      Duration `yaml:"open_timeout"`
	HalfOpenMaxReqs  int      `yaml:"half_open_max_reqs"`
}

// RouteConfig defines a single L7 path-prefix route and its upstream pool.
type RouteConfig struct {
	PathPrefix     string                `yaml:"path_prefix"`
	StripPrefix    bool                  `yaml:"strip_prefix"`
	Timeout        Duration              `yaml:"timeout"`
	Balancer       string                `yaml:"balancer"`
	Backends       []string              `yaml:"backends"`
	HealthCheck    *HealthCheckConfig    `yaml:"health_check"`
	Retry          *RetryConfig          `yaml:"retry"`
	CircuitBreaker *CircuitBreakerConfig `yaml:"circuit_breaker"`
}

// Load reads, parses, applies defaults to, and validates a YAML config file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %q: %w", path, err)
	}
	return Parse(data)
}

// Parse decodes YAML bytes, applies defaults, and validates the configuration.
func Parse(data []byte) (*Config, error) {
	var cfg Config
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse yaml: %w", err)
	}
	applyDefaults(&cfg)
	if err := validate(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func applyDefaults(cfg *Config) {
	if cfg.Listen == "" {
		cfg.Listen = DefaultListen
	}
	if cfg.ReadHeaderTimeout.Duration == 0 {
		cfg.ReadHeaderTimeout.Duration = DefaultReadHeaderTimeout
	}
	if cfg.IdleTimeout.Duration == 0 {
		cfg.IdleTimeout.Duration = DefaultIdleTimeout
	}
	for i := range cfg.Routes {
		if cfg.Routes[i].Timeout.Duration == 0 {
			cfg.Routes[i].Timeout.Duration = DefaultRouteTimeout
		}
		if cfg.Routes[i].Balancer == "" {
			cfg.Routes[i].Balancer = DefaultBalancer
		}
		if hc := cfg.Routes[i].HealthCheck; hc != nil {
			if hc.Interval.Duration == 0 {
				hc.Interval.Duration = DefaultHealthCheckInterval
			}
			if hc.Timeout.Duration == 0 {
				hc.Timeout.Duration = DefaultHealthCheckTimeout
			}
			if hc.UnhealthyThreshold == 0 {
				hc.UnhealthyThreshold = DefaultHealthCheckUnhealthyThreshold
			}
			if hc.HealthyThreshold == 0 {
				hc.HealthyThreshold = DefaultHealthCheckHealthyThreshold
			}
		}
		if rt := cfg.Routes[i].Retry; rt != nil {
			if rt.MaxAttempts == 0 {
				rt.MaxAttempts = DefaultRetryMaxAttempts
			}
			if rt.Backoff.Duration == 0 {
				rt.Backoff.Duration = DefaultRetryBackoff
			}
		}
		if cb := cfg.Routes[i].CircuitBreaker; cb != nil {
			if cb.FailureThreshold == 0 {
				cb.FailureThreshold = DefaultCircuitFailureThreshold
			}
			if cb.OpenTimeout.Duration == 0 {
				cb.OpenTimeout.Duration = DefaultCircuitOpenTimeout
			}
			if cb.HalfOpenMaxReqs == 0 {
				cb.HalfOpenMaxReqs = DefaultCircuitHalfOpenMaxReqs
			}
		}
	}
}

func validate(cfg *Config) error {
	if cfg.ReadHeaderTimeout.Duration < 0 {
		return fmt.Errorf("read_header_timeout must not be negative")
	}
	if cfg.IdleTimeout.Duration < 0 {
		return fmt.Errorf("idle_timeout must not be negative")
	}
	if cfg.TLS != nil && (cfg.TLS.CertFile == "" || cfg.TLS.KeyFile == "") {
		return fmt.Errorf("tls.cert_file and tls.key_file are both required")
	}
	if len(cfg.Routes) == 0 {
		return fmt.Errorf("at least one route is required")
	}

	seen := make(map[string]struct{}, len(cfg.Routes))
	for i, r := range cfg.Routes {
		if r.PathPrefix == "" || !strings.HasPrefix(r.PathPrefix, "/") {
			return fmt.Errorf("route %d: path_prefix %q must start with '/'", i, r.PathPrefix)
		}
		key := canonicalPrefix(r.PathPrefix)
		if _, dup := seen[key]; dup {
			return fmt.Errorf("route %d: duplicate path_prefix %q", i, r.PathPrefix)
		}
		seen[key] = struct{}{}

		if r.Timeout.Duration < 0 {
			return fmt.Errorf("route %q: timeout must not be negative", r.PathPrefix)
		}
		if r.Balancer != BalancerRoundRobin && r.Balancer != BalancerLeastConn {
			return fmt.Errorf("route %q: unsupported balancer %q (supported: %s, %s)",
				r.PathPrefix, r.Balancer, BalancerRoundRobin, BalancerLeastConn)
		}
		if len(r.Backends) == 0 {
			return fmt.Errorf("route %q: at least one backend is required", r.PathPrefix)
		}
		for j, raw := range r.Backends {
			u, err := url.Parse(raw)
			if err != nil {
				return fmt.Errorf("route %q backend %d: invalid url %q: %w", r.PathPrefix, j, raw, err)
			}
			if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return fmt.Errorf("route %q backend %d: url %q must use http or https scheme with a host", r.PathPrefix, j, raw)
			}
		}
		if hc := r.HealthCheck; hc != nil {
			if hc.Path == "" || !strings.HasPrefix(hc.Path, "/") {
				return fmt.Errorf("route %q: health_check.path %q must start with '/'", r.PathPrefix, hc.Path)
			}
			if hc.Interval.Duration <= 0 {
				return fmt.Errorf("route %q: health_check.interval must be positive", r.PathPrefix)
			}
			if hc.Timeout.Duration <= 0 {
				return fmt.Errorf("route %q: health_check.timeout must be positive", r.PathPrefix)
			}
			if hc.Timeout.Duration > hc.Interval.Duration {
				return fmt.Errorf("route %q: health_check.timeout must not exceed interval", r.PathPrefix)
			}
			if hc.UnhealthyThreshold < 1 {
				return fmt.Errorf("route %q: health_check.unhealthy_threshold must be at least 1", r.PathPrefix)
			}
			if hc.HealthyThreshold < 1 {
				return fmt.Errorf("route %q: health_check.healthy_threshold must be at least 1", r.PathPrefix)
			}
		}
		if rt := r.Retry; rt != nil {
			if rt.MaxAttempts < 1 {
				return fmt.Errorf("route %q: retry.max_attempts must be at least 1", r.PathPrefix)
			}
			if rt.Backoff.Duration < 0 {
				return fmt.Errorf("route %q: retry.backoff must not be negative", r.PathPrefix)
			}
		}
		if cb := r.CircuitBreaker; cb != nil {
			if cb.FailureThreshold < 1 {
				return fmt.Errorf("route %q: circuit_breaker.failure_threshold must be at least 1", r.PathPrefix)
			}
			if cb.OpenTimeout.Duration <= 0 {
				return fmt.Errorf("route %q: circuit_breaker.open_timeout must be positive", r.PathPrefix)
			}
			if cb.HalfOpenMaxReqs < 1 {
				return fmt.Errorf("route %q: circuit_breaker.half_open_max_reqs must be at least 1", r.PathPrefix)
			}
		}
	}
	return nil
}

func canonicalPrefix(p string) string {
	trimmed := strings.TrimRight(p, "/")
	if trimmed == "" {
		return "/"
	}
	return trimmed
}
