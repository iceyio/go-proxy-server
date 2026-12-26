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

type Backend struct {
	RawURL          string
	URL             *url.URL
	proxy           *httputil.ReverseProxy
	activeConns     atomic.Int64
	healthy         atomic.Bool
	healthMu        sync.Mutex
	consecFailures  int
	consecSuccesses int
	breaker         *circuitBreaker
	totalReqs       atomic.Uint64
	errorReqs       atomic.Uint64
	latency         latencyTracker
}

func (b *Backend) ActiveConns() int64 {
	return b.activeConns.Load()
}

type Route struct {
	PathPrefix  string
	StripPrefix bool
	Timeout     time.Duration
	Balancer    string
	Retry       *config.RetryConfig
	Backends    []*Backend
	balancer    Balancer
}

func (r *Route) Acquire() (*Backend, bool) {
	return r.balancer.Acquire()
}

func (r *Route) AcquireExcluding(excluded []*Backend) (*Backend, bool) {
	return r.balancer.AcquireExcluding(excluded)
}

func (r *Route) Release(b *Backend) {
	r.balancer.Release(b)
}

type retryStatusError struct {
	status int
}

func (e retryStatusError) Error() string {
	return fmt.Sprintf("retryable upstream status %d", e.status)
}

type attemptStateKey struct{}

type attemptState struct {
	canRetry        bool
	isProbe         bool
	routeCtx        context.Context
	retryErr        error
	circuitRecorded bool
	attemptErr      bool
	statusCode      int
}

func attemptStateFromContext(ctx context.Context) *attemptState {
	if st, ok := ctx.Value(attemptStateKey{}).(*attemptState); ok && st != nil {
		return st
	}
	return &attemptState{routeCtx: ctx}
}

func isRetryableRequest(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
	default:
		return false
	}
	return r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0
}

func isRetryableStatus(code int) bool {
	return code == http.StatusBadGateway ||
		code == http.StatusServiceUnavailable ||
		code == http.StatusGatewayTimeout
}

type Router struct {
	routes    []*Route
	transport *http.Transport
	logger    *slog.Logger
	cancel    context.CancelFunc
	wg        sync.WaitGroup
	startedAt time.Time
	totalReqs atomic.Uint64
	errorReqs atomic.Uint64
	retries   atomic.Uint64
}

func (rt *Router) Close() {
	if rt.cancel != nil {
		rt.cancel()
	}
	rt.wg.Wait()
	rt.transport.CloseIdleConnections()
}

type Snapshot struct {
	TimestampMS int64           `json:"timestamp_ms" cbor:"timestamp_ms"`
	UptimeSec   int64           `json:"uptime_sec" cbor:"uptime_sec"`
	TotalReqs   uint64          `json:"total_reqs" cbor:"total_reqs"`
	ErrorReqs   uint64          `json:"error_reqs" cbor:"error_reqs"`
	Retries     uint64          `json:"retries" cbor:"retries"`
	Routes      []RouteSnapshot `json:"routes" cbor:"routes"`
}

type BackendSnapshot struct {
	URL          string  `json:"url" cbor:"url"`
	ActiveConns  int64   `json:"active_conns" cbor:"active_conns"`
	Healthy      bool    `json:"healthy" cbor:"healthy"`
	CircuitState string  `json:"circuit_state,omitempty" cbor:"circuit_state,omitempty"`
	TotalReqs    uint64  `json:"total_reqs" cbor:"total_reqs"`
	ErrorReqs    uint64  `json:"error_reqs" cbor:"error_reqs"`
	AvgLatencyMS float64 `json:"avg_latency_ms" cbor:"avg_latency_ms"`
	P95LatencyMS float64 `json:"p95_latency_ms" cbor:"p95_latency_ms"`
}

type RouteSnapshot struct {
	PathPrefix  string            `json:"path_prefix" cbor:"path_prefix"`
	StripPrefix bool              `json:"strip_prefix" cbor:"strip_prefix"`
	TimeoutMS   int64             `json:"timeout_ms" cbor:"timeout_ms"`
	Balancer    string            `json:"balancer" cbor:"balancer"`
	Backends    []BackendSnapshot `json:"backends" cbor:"backends"`
}

func NewRouter(cfg *config.Config, logger *slog.Logger) (*Router, error) {
	if cfg == nil {
		return nil, fmt.Errorf("config must not be nil")
	}
	if logger == nil {
		logger = slog.Default()
	}

	// higher per-host pool limits than http.DefaultTransport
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
		var retryCfg *config.RetryConfig
		if rc.Retry != nil {
			copied := *rc.Retry
			if copied.MaxAttempts < 1 {
				copied.MaxAttempts = config.DefaultRetryMaxAttempts
			}
			if copied.Backoff.Duration < 0 {
				copied.Backoff.Duration = config.DefaultRetryBackoff
			}
			retryCfg = &copied
		}
		route := &Route{
			PathPrefix:  rc.PathPrefix,
			StripPrefix: rc.StripPrefix,
			Timeout:     rc.Timeout.Duration,
			Balancer:    balancerName,
			Retry:       retryCfg,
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
			if rc.CircuitBreaker != nil {
				backend.breaker = newCircuitBreaker(rc.CircuitBreaker)
			}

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
					st := attemptStateFromContext(r.Context())
					if errors.Is(err, context.Canceled) {
						if backend.breaker != nil && !st.circuitRecorded {
							backend.breaker.recordCancel(st.isProbe)
							st.circuitRecorded = true
						}
						return
					}
					var rse retryStatusError
					if errors.As(err, &rse) {
						st.retryErr = err
						return
					}
					st.attemptErr = true
					if hc != nil && backend.recordFailure(hc.UnhealthyThreshold) {
						logger.Warn("backend marked unhealthy",
							"route", prefix,
							"backend", targetURL.String(),
							"reason", "passive_error",
						)
					}
					if backend.breaker != nil && !st.circuitRecorded {
						if to := backend.breaker.recordFailure(st.isProbe); to != "" {
							logger.Warn("circuit breaker state changed",
								"route", prefix,
								"backend", targetURL.String(),
								"state", to,
							)
						}
						st.circuitRecorded = true
					}
					if st.canRetry && st.routeCtx.Err() == nil {
						st.retryErr = err
						return
					}
					logger.Error("upstream request failed",
						"route", prefix,
						"backend", targetURL.String(),
						"method", r.Method,
						"path", r.URL.Path,
						"err", err,
					)
					writeProxyError(w, err)
				},
				ModifyResponse: func(resp *http.Response) error {
					st := attemptStateFromContext(resp.Request.Context())
					st.statusCode = resp.StatusCode
					st.attemptErr = resp.StatusCode >= http.StatusInternalServerError
					if resp.StatusCode >= http.StatusInternalServerError {
						if hc != nil && backend.recordFailure(hc.UnhealthyThreshold) {
							logger.Warn("backend marked unhealthy",
								"route", prefix,
								"backend", targetURL.String(),
								"reason", "passive_status",
								"status", resp.StatusCode,
							)
						}
						if backend.breaker != nil {
							if to := backend.breaker.recordFailure(st.isProbe); to != "" {
								logger.Warn("circuit breaker state changed",
									"route", prefix,
									"backend", targetURL.String(),
									"state", to,
								)
							}
							st.circuitRecorded = true
						}
						if st.canRetry && isRetryableStatus(resp.StatusCode) {
							return retryStatusError{status: resp.StatusCode}
						}
						return nil
					}
					if hc != nil {
						backend.recordTrafficSuccess()
					}
					if backend.breaker != nil {
						if to := backend.breaker.recordSuccess(st.isProbe); to != "" {
							logger.Info("circuit breaker state changed",
								"route", prefix,
								"backend", targetURL.String(),
								"state", to,
							)
						}
						st.circuitRecorded = true
					}
					return nil
				},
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

	// longest prefix wins
	slices.SortStableFunc(routes, func(a, b *Route) int {
		return len(b.PathPrefix) - len(a.PathPrefix)
	})

	ctx, cancel := context.WithCancel(context.Background())
	rt := &Router{
		routes:    routes,
		transport: transport,
		logger:    logger,
		cancel:    cancel,
		startedAt: time.Now(),
	}
	for _, p := range probes {
		rt.startHealthChecker(ctx, p.route, p.hc)
	}
	return rt, nil
}

func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	route := rt.match(r.URL.Path)
	if route == nil {
		http.NotFound(w, r)
		return
	}

	rt.totalReqs.Add(1)

	routeCtx := r.Context()
	if route.Timeout > 0 {
		var cancel context.CancelFunc
		routeCtx, cancel = context.WithTimeout(routeCtx, route.Timeout)
		defer cancel()
	}

	maxAttempts := 1
	if route.Retry != nil && route.Retry.MaxAttempts > 1 && isRetryableRequest(r) {
		maxAttempts = route.Retry.MaxAttempts
	}

	var tried []*Backend
	var lastErr error
	for attempt := range maxAttempts {
		if attempt > 0 {
			rt.retries.Add(1)
			if route.Retry != nil && route.Retry.Backoff.Duration > 0 {
				shift := min(attempt-1, 6)
				delay := route.Retry.Backoff.Duration << shift
				timer := time.NewTimer(delay)
				select {
				case <-timer.C:
				case <-routeCtx.Done():
					timer.Stop()
					rt.errorReqs.Add(1)
					if errors.Is(routeCtx.Err(), context.DeadlineExceeded) {
						http.Error(w, "gateway timeout", http.StatusGatewayTimeout)
					}
					return
				}
			}
		}

		backend, isProbe := route.AcquireExcluding(tried)
		if backend == nil {
			rt.errorReqs.Add(1)
			if attempt == 0 {
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
				return
			}
			writeProxyError(w, lastErr)
			return
		}

		retryErr, attemptErr := rt.runAttempt(w, r, routeCtx, route, backend, isProbe, attempt < maxAttempts-1)
		if retryErr == nil {
			if attemptErr {
				rt.errorReqs.Add(1)
			}
			return
		}
		tried = append(tried, backend)
		lastErr = retryErr
	}
}

func (rt *Router) runAttempt(w http.ResponseWriter, r *http.Request, routeCtx context.Context, route *Route, backend *Backend, isProbe bool, canRetry bool) (error, bool) {
	defer route.Release(backend)
	st := &attemptState{
		canRetry: canRetry,
		isProbe:  isProbe,
		routeCtx: routeCtx,
	}
	defer func() {
		if isProbe && backend.breaker != nil && !st.circuitRecorded {
			backend.breaker.recordCancel(true)
		}
	}()
	start := time.Now()
	attemptCtx := context.WithValue(routeCtx, attemptStateKey{}, st)
	backend.proxy.ServeHTTP(w, r.WithContext(attemptCtx))
	backend.recordOutcome(time.Since(start), st.attemptErr)
	return st.retryErr, st.attemptErr
}

func writeProxyError(w http.ResponseWriter, err error) {
	var rse retryStatusError
	if errors.As(err, &rse) {
		http.Error(w, http.StatusText(rse.status), rse.status)
		return
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		http.Error(w, "gateway timeout", http.StatusGatewayTimeout)
		return
	}
	http.Error(w, "bad gateway", http.StatusBadGateway)
}

func (rt *Router) Snapshot() Snapshot {
	out := make([]RouteSnapshot, len(rt.routes))
	for i, r := range rt.routes {
		backends := make([]BackendSnapshot, len(r.Backends))
		for j, b := range r.Backends {
			avgMS, p95MS := b.latency.stats()
			backends[j] = BackendSnapshot{
				URL:          b.RawURL,
				ActiveConns:  b.ActiveConns(),
				Healthy:      b.Healthy(),
				CircuitState: string(b.CircuitState()),
				TotalReqs:    b.totalReqs.Load(),
				ErrorReqs:    b.errorReqs.Load(),
				AvgLatencyMS: avgMS,
				P95LatencyMS: p95MS,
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
	var uptime int64
	if !rt.startedAt.IsZero() {
		uptime = int64(time.Since(rt.startedAt).Seconds())
	}
	return Snapshot{
		TimestampMS: time.Now().UnixMilli(),
		UptimeSec:   uptime,
		TotalReqs:   rt.totalReqs.Load(),
		ErrorReqs:   rt.errorReqs.Load(),
		Retries:     rt.retries.Load(),
		Routes:      out,
	}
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
