package proxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/iceyio/go-proxy-server/internal/config"
)

func TestLeastConnRoutesAwayFromSlowBackend(t *testing.T) {
	started := make(chan struct{})
	releaseSlow := make(chan struct{})
	var startOnce sync.Once

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		startOnce.Do(func() { close(started) })
		select {
		case <-releaseSlow:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"backend": "slow"})
	}))
	defer slow.Close()

	fast := newEchoServer(t, "fast")

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerLeastConn,
				Backends:   []string{slow.URL, fast.URL},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	done := make(chan error, 1)
	go func() {
		resp, err := http.Get(ps.URL + "/slow")
		if err != nil {
			done <- err
			return
		}
		resp.Body.Close()
		done <- nil
	}()

	<-started

	snap := rt.Snapshot()
	if got := snap.Routes[0].Backends[0].ActiveConns; got != 1 {
		t.Fatalf("slow ActiveConns = %d, want 1", got)
	}
	if got := snap.Routes[0].Backends[1].ActiveConns; got != 0 {
		t.Fatalf("fast ActiveConns = %d, want 0", got)
	}

	for i := range 5 {
		resp, err := http.Get(ps.URL + "/fast")
		if err != nil {
			t.Fatalf("req %d: %v", i, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatalf("req %d decode: %v", i, err)
		}
		resp.Body.Close()
		if body["backend"] != "fast" {
			t.Errorf("req %d: backend = %q, want fast", i, body["backend"])
		}
	}

	close(releaseSlow)
	if err := <-done; err != nil {
		t.Fatalf("slow req: %v", err)
	}

	snap = rt.Snapshot()
	for i, b := range snap.Routes[0].Backends {
		if b.ActiveConns != 0 {
			t.Errorf("backend %d (%s) ActiveConns = %d, want 0", i, b.URL, b.ActiveConns)
		}
	}
}

func TestLeastConnTieBreakingAndConcurrency(t *testing.T) {
	b1 := newEchoServer(t, "b1")
	b2 := newEchoServer(t, "b2")
	b3 := newEchoServer(t, "b3")

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   config.BalancerLeastConn,
				Backends:   []string{b1.URL, b2.URL, b3.URL},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	wantOrder := []string{"b1", "b2", "b3", "b1", "b2", "b3"}
	for i, want := range wantOrder {
		resp, err := http.Get(ps.URL + "/check")
		if err != nil {
			t.Fatalf("seq req %d: %v", i, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatalf("seq req %d decode: %v", i, err)
		}
		resp.Body.Close()
		if body["backend"] != want {
			t.Fatalf("seq req %d: got %q, want %q", i, body["backend"], want)
		}
	}

	const total = 30
	var wg sync.WaitGroup
	for range total {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(ps.URL + "/check")
			if err != nil {
				t.Errorf("concurrent req: %v", err)
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("concurrent status = %d, want 200", resp.StatusCode)
			}
		}()
	}
	wg.Wait()

	for i, b := range rt.Snapshot().Routes[0].Backends {
		if b.ActiveConns != 0 {
			t.Errorf("backend %d ActiveConns = %d, want 0", i, b.ActiveConns)
		}
	}
}

func TestLeastConnReleasesOnTimeoutAndError(t *testing.T) {
	t.Run("timeout", func(t *testing.T) {
		slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-time.After(500 * time.Millisecond):
				w.WriteHeader(http.StatusOK)
			case <-r.Context().Done():
			}
		}))
		defer slow.Close()

		rt := mustRouter(t, &config.Config{
			Routes: []config.RouteConfig{
				{
					PathPrefix: "/",
					Timeout:    config.Duration{Duration: 50 * time.Millisecond},
					Balancer:   config.BalancerLeastConn,
					Backends:   []string{slow.URL},
				},
			},
		})
		ps := httptest.NewServer(rt)
		defer ps.Close()

		resp, err := http.Get(ps.URL + "/slow")
		if err != nil {
			t.Fatalf("GET /slow: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusGatewayTimeout {
			t.Fatalf("status = %d, want 504", resp.StatusCode)
		}
		if got := rt.Snapshot().Routes[0].Backends[0].ActiveConns; got != 0 {
			t.Fatalf("ActiveConns = %d, want 0", got)
		}
	})

	t.Run("unreachable", func(t *testing.T) {
		dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		deadURL := dead.URL
		dead.Close()

		rt := mustRouter(t, &config.Config{
			Routes: []config.RouteConfig{
				{
					PathPrefix: "/",
					Timeout:    config.Duration{Duration: 2 * time.Second},
					Balancer:   config.BalancerLeastConn,
					Backends:   []string{deadURL},
				},
			},
		})
		ps := httptest.NewServer(rt)
		defer ps.Close()

		resp, err := http.Get(ps.URL + "/down")
		if err != nil {
			t.Fatalf("GET /down: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", resp.StatusCode)
		}
		if got := rt.Snapshot().Routes[0].Backends[0].ActiveConns; got != 0 {
			t.Fatalf("ActiveConns = %d, want 0", got)
		}
	})
}

func TestNewRouterRejectsUnknownBalancer(t *testing.T) {
	_, err := NewRouter(&config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/api",
				Balancer:   "random",
				Backends:   []string{"http://127.0.0.1:9001"},
			},
		},
	}, quietLogger())
	if err == nil {
		t.Fatal("expected error for unknown balancer, got nil")
	}
}

func BenchmarkBalancers(b *testing.B) {
	makeBackends := func() []*Backend {
		list := []*Backend{
			{RawURL: "http://127.0.0.1:9001"},
			{RawURL: "http://127.0.0.1:9002"},
			{RawURL: "http://127.0.0.1:9003"},
		}
		for _, be := range list {
			be.healthy.Store(true)
		}
		return list
	}

	b.Run("round_robin", func(b *testing.B) {
		bal, err := newBalancer(config.BalancerRoundRobin, makeBackends())
		if err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				be, _ := bal.Acquire()
				bal.Release(be)
			}
		})
	})

	b.Run("least_conn", func(b *testing.B) {
		bal, err := newBalancer(config.BalancerLeastConn, makeBackends())
		if err != nil {
			b.Fatal(err)
		}
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				be, _ := bal.Acquire()
				bal.Release(be)
			}
		})
	})
}
