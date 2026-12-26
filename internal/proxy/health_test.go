package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iceyio/go-proxy-server/internal/config"
)

func waitForCondition(t *testing.T, timeout time.Duration, fn func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", msg)
}

func TestActiveHealthCheckEjectsAndRecoversBackend(t *testing.T) {
	var b1Healthy atomic.Bool
	b1Healthy.Store(true)

	b1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			if !b1Healthy.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"backend": "b1"})
	}))
	defer b1.Close()

	b2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"backend": "b2"})
	}))
	defer b2.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{b1.URL, b2.URL},
				HealthCheck: &config.HealthCheckConfig{
					Path:               "/health",
					Interval:           config.Duration{Duration: 20 * time.Millisecond},
					Timeout:            config.Duration{Duration: 15 * time.Millisecond},
					UnhealthyThreshold: 2,
					HealthyThreshold:   2,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	b1Healthy.Store(false)
	waitForCondition(t, time.Second, func() bool {
		return !rt.Snapshot().Routes[0].Backends[0].Healthy
	}, "b1 to be marked unhealthy")

	for i := range 6 {
		resp, err := http.Get(ps.URL + "/item")
		if err != nil {
			t.Fatalf("ejected req %d: %v", i, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatalf("ejected decode %d: %v", i, err)
		}
		resp.Body.Close()
		if body["backend"] != "b2" {
			t.Fatalf("ejected req %d: got %q, want b2", i, body["backend"])
		}
	}

	b1Healthy.Store(true)
	waitForCondition(t, time.Second, func() bool {
		return rt.Snapshot().Routes[0].Backends[0].Healthy
	}, "b1 to recover")

	seen := make(map[string]int)
	for i := range 6 {
		resp, err := http.Get(ps.URL + "/item")
		if err != nil {
			t.Fatalf("recovered req %d: %v", i, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatalf("recovered decode %d: %v", i, err)
		}
		resp.Body.Close()
		seen[body["backend"]]++
	}
	if seen["b1"] == 0 || seen["b2"] == 0 {
		t.Fatalf("expected traffic to both backends after recovery, got %v", seen)
	}
}

func TestPassiveHealthCheckEjectsOn5xx(t *testing.T) {
	b1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer b1.Close()

	b2 := newEchoServer(t, "b2")

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{b1.URL, b2.URL},
				HealthCheck: &config.HealthCheckConfig{
					Path:               "/health",
					Interval:           config.Duration{Duration: 10 * time.Second},
					Timeout:            config.Duration{Duration: 2 * time.Second},
					UnhealthyThreshold: 2,
					HealthyThreshold:   2,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	// Drive 4 requests across round-robin: b1 gets 2 x 503 and is ejected.
	for range 4 {
		resp, err := http.Get(ps.URL + "/check")
		if err != nil {
			t.Fatalf("GET /check: %v", err)
		}
		resp.Body.Close()
	}

	if rt.Snapshot().Routes[0].Backends[0].Healthy {
		t.Fatal("expected b1 to be marked unhealthy after 2 5xx responses")
	}

	for i := range 4 {
		resp, err := http.Get(ps.URL + "/check")
		if err != nil {
			t.Fatalf("post-eject req %d: %v", i, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatalf("decode %d: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || body["backend"] != "b2" {
			t.Fatalf("post-eject req %d: status=%d backend=%q, want 200 b2", i, resp.StatusCode, body["backend"])
		}
	}
}

func TestPassiveHealthCheckEjectsOnTransportError(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	b2 := newEchoServer(t, "b2")

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{deadURL, b2.URL},
				HealthCheck: &config.HealthCheckConfig{
					Path:               "/health",
					Interval:           config.Duration{Duration: 10 * time.Second},
					Timeout:            config.Duration{Duration: 2 * time.Second},
					UnhealthyThreshold: 2,
					HealthyThreshold:   2,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	for range 4 {
		resp, err := http.Get(ps.URL + "/check")
		if err != nil {
			t.Fatalf("GET /check: %v", err)
		}
		resp.Body.Close()
	}

	if rt.Snapshot().Routes[0].Backends[0].Healthy {
		t.Fatal("expected dead backend to be marked unhealthy after 2 transport errors")
	}

	for i := range 4 {
		resp, err := http.Get(ps.URL + "/check")
		if err != nil {
			t.Fatalf("post-eject req %d: %v", i, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatalf("decode %d: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || body["backend"] != "b2" {
			t.Fatalf("post-eject req %d: status=%d backend=%q, want 200 b2", i, resp.StatusCode, body["backend"])
		}
	}
}

func TestPassiveHealthCheck4xxResetsFailures(t *testing.T) {
	var seq atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seq.Add(1)%2 == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer backend.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{backend.URL},
				HealthCheck: &config.HealthCheckConfig{
					Path:               "/health",
					Interval:           config.Duration{Duration: 10 * time.Second},
					Timeout:            config.Duration{Duration: 2 * time.Second},
					UnhealthyThreshold: 2,
					HealthyThreshold:   2,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	for i := range 6 {
		resp, err := http.Get(ps.URL + "/check")
		if err != nil {
			t.Fatalf("req %d: %v", i, err)
		}
		resp.Body.Close()
	}

	if !rt.Snapshot().Routes[0].Backends[0].Healthy {
		t.Fatal("expected backend to remain healthy when 404 resets consecutive 5xx failures")
	}
}

func TestAllBackendsUnhealthyReturns503(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{backend.URL},
				HealthCheck: &config.HealthCheckConfig{
					Path:               "/health",
					Interval:           config.Duration{Duration: 20 * time.Millisecond},
					Timeout:            config.Duration{Duration: 15 * time.Millisecond},
					UnhealthyThreshold: 1,
					HealthyThreshold:   1,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	waitForCondition(t, time.Second, func() bool {
		return !rt.Snapshot().Routes[0].Backends[0].Healthy
	}, "single backend to be marked unhealthy")

	resp, err := http.Get(ps.URL + "/check")
	if err != nil {
		t.Fatalf("GET /check: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}

func TestHealthCheckDoesNotFollowRedirects(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			http.Redirect(w, r, "/ok", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{backend.URL},
				HealthCheck: &config.HealthCheckConfig{
					Path:               "/health",
					Interval:           config.Duration{Duration: 20 * time.Millisecond},
					Timeout:            config.Duration{Duration: 15 * time.Millisecond},
					UnhealthyThreshold: 2,
					HealthyThreshold:   1,
				},
			},
		},
	})

	waitForCondition(t, time.Second, func() bool {
		return !rt.Snapshot().Routes[0].Backends[0].Healthy
	}, "redirecting health endpoint to be treated as unhealthy")
}

func TestRouterCloseStopsHealthChecks(t *testing.T) {
	var probes atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health" {
			probes.Add(1)
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	rt, err := NewRouter(&config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{backend.URL},
				HealthCheck: &config.HealthCheckConfig{
					Path:               "/health",
					Interval:           config.Duration{Duration: 15 * time.Millisecond},
					Timeout:            config.Duration{Duration: 10 * time.Millisecond},
					UnhealthyThreshold: 2,
					HealthyThreshold:   1,
				},
			},
		},
	}, quietLogger())
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}

	waitForCondition(t, time.Second, func() bool {
		return probes.Load() >= 1
	}, "at least one probe before close")

	rt.Close()
	afterClose := probes.Load()
	time.Sleep(60 * time.Millisecond)
	if got := probes.Load(); got != afterClose {
		t.Fatalf("probes continued after Close: before=%d after=%d", afterClose, got)
	}
}
