package proxy

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/iceyio/go-proxy-server/internal/config"
)

func TestRetryGetOnTransportErrorSucceedsOnHealthyBackend(t *testing.T) {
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
				Retry: &config.RetryConfig{
					MaxAttempts: 2,
					Backoff:     config.Duration{Duration: time.Millisecond},
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	resp, err := http.Get(ps.URL + "/item")
	if err != nil {
		t.Fatalf("GET /item: %v", err)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		resp.Body.Close()
		t.Fatalf("decode: %v", err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK || body["backend"] != "b2" {
		t.Fatalf("got status=%d backend=%q, want 200 b2", resp.StatusCode, body["backend"])
	}
}

func TestRetryGetOn503SucceedsOnHealthyBackend(t *testing.T) {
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
				Retry: &config.RetryConfig{
					MaxAttempts: 2,
					Backoff:     config.Duration{Duration: time.Millisecond},
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	resp, err := http.Get(ps.URL + "/item")
	if err != nil {
		t.Fatalf("GET /item: %v", err)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		resp.Body.Close()
		t.Fatalf("decode: %v", err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK || body["backend"] != "b2" {
		t.Fatalf("got status=%d backend=%q, want 200 b2", resp.StatusCode, body["backend"])
	}
}

func TestRetryDoesNotRetryPost(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	var b2Hits atomic.Int64
	b2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b2Hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer b2.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{deadURL, b2.URL},
				Retry: &config.RetryConfig{
					MaxAttempts: 2,
					Backoff:     config.Duration{Duration: time.Millisecond},
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	resp, err := http.Post(ps.URL+"/item", "text/plain", strings.NewReader("payload"))
	if err != nil {
		t.Fatalf("POST /item: %v", err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	if b2Hits.Load() != 0 {
		t.Fatalf("b2 hits = %d, want 0 (POST must not be retried)", b2Hits.Load())
	}
}

func TestRetryDoesNotRetry500(t *testing.T) {
	b1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer b1.Close()

	var b2Hits atomic.Int64
	b2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b2Hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer b2.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{b1.URL, b2.URL},
				Retry: &config.RetryConfig{
					MaxAttempts: 2,
					Backoff:     config.Duration{Duration: time.Millisecond},
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	resp, err := http.Get(ps.URL + "/item")
	if err != nil {
		t.Fatalf("GET /item: %v", err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", resp.StatusCode)
	}
	if b2Hits.Load() != 0 {
		t.Fatalf("b2 hits = %d, want 0 (500 must not be retried)", b2Hits.Load())
	}
}

func TestRetryExhaustedReturnsUpstreamStatus(t *testing.T) {
	var b1Hits, b2Hits atomic.Int64
	b1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b1Hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer b1.Close()

	b2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b2Hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer b2.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{b1.URL, b2.URL},
				Retry: &config.RetryConfig{
					MaxAttempts: 2,
					Backoff:     config.Duration{Duration: time.Millisecond},
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	resp, err := http.Get(ps.URL + "/item")
	if err != nil {
		t.Fatalf("GET /item: %v", err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
	if b1Hits.Load() != 1 || b2Hits.Load() != 1 {
		t.Fatalf("hits b1=%d b2=%d, want 1 and 1", b1Hits.Load(), b2Hits.Load())
	}
}

func TestCircuitBreakerTransitionsClosedOpenHalfOpenClosed(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	var hits atomic.Int64

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail.Load() {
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
				CircuitBreaker: &config.CircuitBreakerConfig{
					FailureThreshold: 2,
					OpenTimeout:      config.Duration{Duration: 40 * time.Millisecond},
					HalfOpenMaxReqs:  1,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	for range 2 {
		resp, err := http.Get(ps.URL + "/item")
		if err != nil {
			t.Fatalf("GET /item: %v", err)
		}
		resp.Body.Close()
	}

	if got := rt.Snapshot().Routes[0].Backends[0].CircuitState; got != string(CircuitOpen) {
		t.Fatalf("CircuitState = %q, want %q", got, CircuitOpen)
	}

	hitsBeforeOpen := hits.Load()
	resp, err := http.Get(ps.URL + "/item")
	if err != nil {
		t.Fatalf("GET open: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("open status = %d, want 503", resp.StatusCode)
	}
	if hits.Load() != hitsBeforeOpen {
		t.Fatalf("backend hit while circuit open: before=%d after=%d", hitsBeforeOpen, hits.Load())
	}

	time.Sleep(50 * time.Millisecond)
	fail.Store(false)

	resp, err = http.Get(ps.URL + "/item")
	if err != nil {
		t.Fatalf("GET half_open probe: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("probe status = %d, want 200", resp.StatusCode)
	}
	if got := rt.Snapshot().Routes[0].Backends[0].CircuitState; got != string(CircuitClosed) {
		t.Fatalf("CircuitState after recovery = %q, want %q", got, CircuitClosed)
	}
}

func TestCircuitBreakerHalfOpenFailureReopens(t *testing.T) {
	var hits atomic.Int64
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer backend.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{backend.URL},
				CircuitBreaker: &config.CircuitBreakerConfig{
					FailureThreshold: 2,
					OpenTimeout:      config.Duration{Duration: 40 * time.Millisecond},
					HalfOpenMaxReqs:  1,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	for range 2 {
		resp, err := http.Get(ps.URL + "/item")
		if err != nil {
			t.Fatalf("GET /item: %v", err)
		}
		resp.Body.Close()
	}

	time.Sleep(50 * time.Millisecond)

	// Half-open probe fails and immediately re-opens circuit.
	resp, err := http.Get(ps.URL + "/item")
	if err != nil {
		t.Fatalf("GET probe: %v", err)
	}
	resp.Body.Close()
	if got := rt.Snapshot().Routes[0].Backends[0].CircuitState; got != string(CircuitOpen) {
		t.Fatalf("CircuitState after failed probe = %q, want %q", got, CircuitOpen)
	}

	hitsAfterReopen := hits.Load()
	resp, err = http.Get(ps.URL + "/item")
	if err != nil {
		t.Fatalf("GET reopened: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("reopened status = %d, want 503", resp.StatusCode)
	}
	if hits.Load() != hitsAfterReopen {
		t.Fatalf("backend hit after reopen: before=%d after=%d", hitsAfterReopen, hits.Load())
	}
}

func TestCircuitBreakerHalfOpenLimitsConcurrency(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var probeOnce sync.Once
	var hits atomic.Int64

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		probeOnce.Do(func() {
			close(probeStarted)
			select {
			case <-releaseProbe:
			case <-r.Context().Done():
			}
		})
		w.WriteHeader(http.StatusOK)
	}))
	defer backend.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerRoundRobin,
				Backends:   []string{backend.URL},
				CircuitBreaker: &config.CircuitBreakerConfig{
					FailureThreshold: 2,
					OpenTimeout:      config.Duration{Duration: 40 * time.Millisecond},
					HalfOpenMaxReqs:  1,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	for range 2 {
		resp, err := http.Get(ps.URL + "/item")
		if err != nil {
			t.Fatalf("trip req: %v", err)
		}
		resp.Body.Close()
	}

	time.Sleep(50 * time.Millisecond)
	fail.Store(false)

	done := make(chan int, 1)
	go func() {
		resp, err := http.Get(ps.URL + "/probe")
		if err != nil {
			done <- 0
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()

	<-probeStarted
	hitsDuringProbe := hits.Load()

	resp, err := http.Get(ps.URL + "/concurrent")
	if err != nil {
		t.Fatalf("concurrent req: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("concurrent status = %d, want 503", resp.StatusCode)
	}
	if hits.Load() != hitsDuringProbe {
		t.Fatalf("concurrent request bypassed half_open limit: before=%d after=%d", hitsDuringProbe, hits.Load())
	}

	close(releaseProbe)
	if code := <-done; code != http.StatusOK {
		t.Fatalf("probe status = %d, want 200", code)
	}
	if got := rt.Snapshot().Routes[0].Backends[0].CircuitState; got != string(CircuitClosed) {
		t.Fatalf("CircuitState = %q, want %q", got, CircuitClosed)
	}

	resp, err = http.Get(ps.URL + "/after")
	if err != nil {
		t.Fatalf("after req: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("after status = %d, want 200", resp.StatusCode)
	}
}

func TestCircuitBreakerHalfOpenClientCancelDoesNotWedge(t *testing.T) {
	var fail atomic.Bool
	fail.Store(true)
	probeStarted := make(chan struct{})
	releaseProbe := make(chan struct{})
	var probeOnce sync.Once

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var block bool
		probeOnce.Do(func() {
			block = true
			close(probeStarted)
		})
		if block {
			select {
			case <-releaseProbe:
			case <-r.Context().Done():
			}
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
				CircuitBreaker: &config.CircuitBreakerConfig{
					FailureThreshold: 2,
					OpenTimeout:      config.Duration{Duration: 40 * time.Millisecond},
					HalfOpenMaxReqs:  1,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	for range 2 {
		resp, err := http.Get(ps.URL + "/item")
		if err != nil {
			t.Fatalf("trip req: %v", err)
		}
		resp.Body.Close()
	}

	time.Sleep(50 * time.Millisecond)
	fail.Store(false)

	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ps.URL+"/probe1", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			resp.Body.Close()
		}
	}()

	<-probeStarted
	cancel()
	<-done
	close(releaseProbe)

	// Wait briefly for server-side request handler to release half_open slot.
	waitForCondition(t, time.Second, func() bool {
		return rt.routes[0].Backends[0].canTryCircuit()
	}, "half_open slot to be released after client cancel")

	resp, err := http.Get(ps.URL + "/probe2")
	if err != nil {
		t.Fatalf("probe2: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("probe2 status = %d, want 200", resp.StatusCode)
	}
	if got := rt.Snapshot().Routes[0].Backends[0].CircuitState; got != string(CircuitClosed) {
		t.Fatalf("CircuitState = %q, want %q", got, CircuitClosed)
	}
}

func TestCircuitBreakerSkipsOpenBackendInPool(t *testing.T) {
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
				CircuitBreaker: &config.CircuitBreakerConfig{
					FailureThreshold: 2,
					OpenTimeout:      config.Duration{Duration: 10 * time.Second},
					HalfOpenMaxReqs:  1,
				},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	for range 4 {
		resp, err := http.Get(ps.URL + "/check")
		if err != nil {
			t.Fatalf("trip req: %v", err)
		}
		resp.Body.Close()
	}

	if got := rt.Snapshot().Routes[0].Backends[0].CircuitState; got != string(CircuitOpen) {
		t.Fatalf("b1 CircuitState = %q, want %q", got, CircuitOpen)
	}

	for i := range 5 {
		resp, err := http.Get(ps.URL + "/check")
		if err != nil {
			t.Fatalf("req %d: %v", i, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatalf("decode %d: %v", i, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK || body["backend"] != "b2" {
			t.Fatalf("req %d: status=%d backend=%q, want 200 b2", i, resp.StatusCode, body["backend"])
		}
	}
}
