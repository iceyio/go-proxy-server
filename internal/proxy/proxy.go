package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/iceyio/go-proxy-server/internal/config"
)

// Backend represents a single upstream HTTP/HTTPS target.
type Backend struct {
	RawURL          string
	URL             *url.URL
	proxy           *httputil.ReverseProxy
	activeConns     atomic.Int64
	healthy         atomic.Bool
	healthMu        sync.Mutex
	consecFailures  int
	consecSuccesses int
}

// ActiveConns returns the current number of in-flight requests on this backend.
func (b *Backend) ActiveConns() int64 {
	return b.activeConns.Load()
}

// Route maps a URL path prefix to a pool of upstream backends.
type Route struct {
	PathPrefix  string
	StripPrefix bool
	Timeout     time.Duration
	Balancer    string
	Backends    []*Backend
	balancer    Balancer
}

// Acquire selects the next backend and increments its active connection count.
func (r *Route) Acquire() *Backend {
	return r.balancer.Acquire()
}

// Release decrements the active connection count for a backend acquired from this route.
func (r *Route) Release(b *Backend) {
	r.balancer.Release(b)
}

// Router dispatches incoming HTTP requests to matching routes and backends.
type Router struct {
	routes    []*Route
	transport *http.Transport
	logger    *slog.Logger
	cancel    context.CancelFunc
	wg        sync.WaitGroup
}

// Close stops background health checkers and closes idle upstream connections.
func (rt *Router) Close() {
	if rt.cancel != nil {
		rt.cancel()
	}
	rt.wg.Wait()
	rt.transport.CloseIdleConnections()
}

// Snapshot describes the active routing table for admin APIs in JSON or CBOR.
type Snapshot struct {
	Routes []RouteSnapshot `json:"routes" cbor:"routes"`
}

// BackendSnapshot is the serializable view of a single upstream backend.
type BackendSnapshot struct {
	URL         string `json:"url" cbor:"url"`
	ActiveConns int64  `json:"active_conns" cbor:"active_conns"`
	Healthy     bool   `json:"healthy" cbor:"healthy"`
}

// RouteSnapshot is the serializable view of a single Route.
type RouteSnapshot struct {
	PathPrefix  string            `json:"path_prefix" cbor:"path_prefix"`
	StripPrefix bool              `json:"strip_prefix" cbor:"strip_prefix"`
	TimeoutMS   int64             `json:"timeout_ms" cbor:"timeout_ms"`
	Balancer    string            `json:"balancer" cbor:"balancer"`
	Backends    []BackendSnapshot `json:"backends" cbor:"backends"`
}

// NewRouter compiles a validated Config into a runnable L7 Router.
func NewRouter(cfg *config.Config, logger *slog.Logger) (*Router, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config must not be nil")
	}
	if logger == nil {
		logger = slog.Default()
	}

	// Custom transport with higher per-host pool limits than http.DefaultTransport.
	transport := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   2 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:        512,
		MaxIdleConnsPerHost: 128,
		MaxConnsPerHost:     256,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 3 * time.Second,
	}

	type routeProbe struct {
		route *Route
		hc    *config.HealthCheckConfig
	}

	routes := make([]*Route, 0, len(cfg.Routes))
	var probes []routeProbe
	for _, rc := range cfg.Routes {
		if len(rc.Backends) == 0 {
			return nil, fmt.Errorf("route %q: at least one backend is required", rc.PathPrefix)
		}
		balancerName := rc.Balancer
		if balancerName == "" {
			balancerName = config.DefaultBalancer
		}
		var hc *config.HealthCheckConfig
		if rc.HealthCheck != nil {
			copied := *rc.HealthCheck
			if copied.Interval.Duration <= 0 {
				copied.Interval.Duration = config.DefaultHealthCheckInterval
			}
			if copied.Timeout.Duration <= 0 {
				copied.Timeout.Duration = config.DefaultHealthCheckTimeout
			}
			if copied.UnhealthyThreshold < 1 {
				copied.UnhealthyThreshold = config.DefaultHealthCheckUnhealthyThreshold
			}
			if copied.HealthyThreshold < 1 {
				copied.HealthyThreshold = config.DefaultHealthCheckHealthyThreshold
			}
			hc = &copied
		}
		route := &Route{
			PathPrefix:  rc.PathPrefix,
			StripPrefix: rc.StripPrefix,
			Timeout:     rc.Timeout.Duration,
			Balancer:    balancerName,
			Backends:    make([]*Backend, 0, len(rc.Backends)),
		}
		for _, raw := range rc.Backends {
			u, err := url.Parse(raw)
			if err != nil {
				return nil, fmt.Errorf("route %q: parse backend %q: %w", rc.PathPrefix, raw, err)
			}
			targetURL := u
			prefix := rc.PathPrefix
			strip := rc.StripPrefix

			backend := &Backend{
				RawURL: raw,
				URL:    targetURL,
			}
			backend.healthy.Store(true)

			rp := &httputil.ReverseProxy{
				Transport: transport,
				Rewrite: func(pr *httputil.ProxyRequest) {
					if strip && prefix != "/" {
						trimmed := strings.TrimRight(prefix, "/")
						pr.Out.URL.Path = ensureLeadingSlash(strings.TrimPrefix(pr.Out.URL.Path, trimmed))
						if pr.Out.URL.RawPath != "" {
							if pr.Out.URL.RawPath == trimmed || strings.HasPrefix(pr.Out.URL.RawPath, trimmed+"/") {
								pr.Out.URL.RawPath = ensureLeadingSlash(strings.TrimPrefix(pr.Out.URL.RawPath, trimmed))
							} else {
								pr.Out.URL.RawPath = ""
							}
						}
					}
					pr.SetURL(targetURL)
					pr.SetXForwarded()
				},
				ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
					if errors.Is(err, context.Canceled) {
						return
					}
					if hc != nil && backend.recordFailure(hc.UnhealthyThreshold) {
						logger.Warn("backend marked unhealthy",
							"route", prefix,
							"backend", targetURL.String(),
							"reason", "passive_error",
						)
					}
					logger.Error("upstream request failed",
						"route", prefix,
						"backend", targetURL.String(),
						"method", r.Method,
						"path", r.URL.Path,
						"err", err,
					)
					var netErr net.Error
					if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
						http.Error(w, "gateway timeout", http.StatusGatewayTimeout)
						return
					}
					http.Error(w, "bad gateway", http.StatusBadGateway)
				},
			}
			if hc != nil {
				unhealthyThreshold := hc.UnhealthyThreshold
				rp.ModifyResponse = func(resp *http.Response) error {
					if resp.StatusCode >= http.StatusInternalServerError {
						if backend.recordFailure(unhealthyThreshold) {
							logger.Warn("backend marked unhealthy",
								"route", prefix,
								"backend", targetURL.String(),
								"reason", "passive_status",
								"status", resp.StatusCode,
							)
						}
						return nil
					}
					backend.recordTrafficSuccess()
					return nil
				}
			}

			backend.proxy = rp
			route.Backends = append(route.Backends, backend)
		}
		bal, err := newBalancer(balancerName, route.Backends)
		if err != nil {
			return nil, fmt.Errorf("route %q: %w", rc.PathPrefix, err)
		}
		route.balancer = bal
		routes = append(routes, route)
		if hc != nil {
			probes = append(probes, routeProbe{route: route, hc: hc})
		}
	}

	// Longest prefix wins (e.g. /api/v2 matches before /api and /).
	slices.SortStableFunc(routes, func(a, b *Route) int {
		return len(b.PathPrefix) - len(a.PathPrefix)
	})

	ctx, cancel := context.WithCancel(context.Background())
	rt := &Router{
		routes:    routes,
		transport: transport,
		logger:    logger,
		cancel:    cancel,
	}
	for _, p := range probes {
		rt.startHealthChecker(ctx, p.route, p.hc)
	}
	return rt, nil
}

// ServeHTTP matches the incoming request path to a route and forwards it.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	route := rt.match(r.URL.Path)
	if route == nil {
		http.NotFound(w, r)
		return
	}

	backend := route.Acquire()
	if backend == nil {
		http.Error(w, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	defer route.Release(backend)
	if route.Timeout > 0 {
		ctx, cancel := context.WithTimeout(r.Context(), route.Timeout)
		defer cancel()
		r = r.WithContext(ctx)
	}
	backend.proxy.ServeHTTP(w, r)
}

// Snapshot returns a serializable copy of the current routing table.
func (rt *Router) Snapshot() Snapshot {
	out := make([]RouteSnapshot, len(rt.routes))
	for i, r := range rt.routes {
		backends := make([]BackendSnapshot, len(r.Backends))
		for j, b := range r.Backends {
			backends[j] = BackendSnapshot{
				URL:         b.RawURL,
				ActiveConns: b.ActiveConns(),
				Healthy:     b.Healthy(),
			}
		}
		out[i] = RouteSnapshot{
			PathPrefix:  r.PathPrefix,
			StripPrefix: r.StripPrefix,
			TimeoutMS:   r.Timeout.Milliseconds(),
			Balancer:    r.Balancer,
			Backends:    backends,
		}
	}
	return Snapshot{Routes: out}
}

func (rt *Router) match(reqPath string) *Route {
	for _, r := range rt.routes {
		if matchPrefix(reqPath, r.PathPrefix) {
			return r
		}
	}
	return nil
}

func matchPrefix(reqPath, prefix string) bool {
	if prefix == "/" {
		return true
	}
	if strings.HasSuffix(prefix, "/") {
		return strings.HasPrefix(reqPath, prefix)
	}
	return reqPath == prefix || strings.HasPrefix(reqPath, prefix+"/")
}

func ensureLeadingSlash(p string) string {
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}
