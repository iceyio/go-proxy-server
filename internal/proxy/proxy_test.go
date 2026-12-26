package proxy

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/iceyio/go-proxy-server/internal/config"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func newEchoServer(t *testing.T, name string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"backend":           name,
			"path":              r.URL.Path,
			"query":             r.URL.RawQuery,
			"x_forwarded_for":   r.Header.Get("X-Forwarded-For"),
			"x_forwarded_host":  r.Header.Get("X-Forwarded-Host"),
			"x_forwarded_proto": r.Header.Get("X-Forwarded-Proto"),
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

func mustRouter(t *testing.T, cfg *config.Config) *Router {
	t.Helper()
	rt, err := NewRouter(cfg, quietLogger())
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	t.Cleanup(rt.Close)
	return rt
}

func TestRoutingLongestPrefixAndSegmentBoundary(t *testing.T) {
	api := newEchoServer(t, "api")
	v2 := newEchoServer(t, "v2")
	root := newEchoServer(t, "root")

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/api", Balancer: "round_robin", Backends: []string{api.URL}},
			{PathPrefix: "/api/v2", Balancer: "round_robin", Backends: []string{v2.URL}},
			{PathPrefix: "/", Balancer: "round_robin", Backends: []string{root.URL}},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	tests := []struct {
		path        string
		wantBackend string
	}{
		{"/api/v2/items", "v2"},
		{"/api/users", "api"},
		{"/api", "api"},
		{"/apiv2", "root"}, // must NOT match /api
		{"/other", "root"},
	}

	for _, tc := range tests {
		resp, err := http.Get(ps.URL + tc.path)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.path, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatalf("decode %s: %v", tc.path, err)
		}
		resp.Body.Close()
		if body["backend"] != tc.wantBackend {
			t.Errorf("GET %s: backend = %q, want %q", tc.path, body["backend"], tc.wantBackend)
		}
	}
}

func TestUnmatchedRouteReturns404(t *testing.T) {
	api := newEchoServer(t, "api")
	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/api", Balancer: "round_robin", Backends: []string{api.URL}},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	for _, path := range []string{"/", "/apiv2", "/health"} {
		resp, err := http.Get(ps.URL + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("GET %s: status = %d, want 404", path, resp.StatusCode)
		}
	}
}

func TestStripPrefixAndQueryPreserved(t *testing.T) {
	backend := newEchoServer(t, "api")
	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix:  "/api",
				StripPrefix: true,
				Balancer:    "round_robin",
				Backends:    []string{backend.URL},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	tests := []struct {
		reqPath   string
		wantPath  string
		wantQuery string
	}{
		{"/api", "/", ""},
		{"/api/users", "/users", ""},
		{"/api/users?page=2&sort=asc", "/users", "page=2&sort=asc"},
	}

	for _, tc := range tests {
		resp, err := http.Get(ps.URL + tc.reqPath)
		if err != nil {
			t.Fatalf("GET %s: %v", tc.reqPath, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			resp.Body.Close()
			t.Fatalf("decode %s: %v", tc.reqPath, err)
		}
		resp.Body.Close()
		if body["path"] != tc.wantPath || body["query"] != tc.wantQuery {
			t.Errorf("GET %s: got path=%q query=%q, want path=%q query=%q",
				tc.reqPath, body["path"], body["query"], tc.wantPath, tc.wantQuery)
		}
	}
}

func TestRoundRobinDistributionAndConcurrency(t *testing.T) {
	b1 := newEchoServer(t, "b1")
	b2 := newEchoServer(t, "b2")
	b3 := newEchoServer(t, "b3")

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Balancer:   "round_robin",
				Backends:   []string{b1.URL, b2.URL, b3.URL},
			},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	// Sequential check verifies strict rotation.
	wantOrder := []string{"b1", "b2", "b3", "b1", "b2", "b3"}
	for i, want := range wantOrder {
		resp, err := http.Get(ps.URL + "/check")
		if err != nil {
			t.Fatalf("seq req %d: %v", i, err)
		}
		var body map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if body["backend"] != want {
			t.Fatalf("seq req %d: got %q, want %q", i, body["backend"], want)
		}
	}

	// Concurrent check verifies race safety and balanced counts.
	const total = 30
	var (
		mu     sync.Mutex
		counts = make(map[string]int)
		wg     sync.WaitGroup
	)
	for range total {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(ps.URL + "/check")
			if err != nil {
				t.Errorf("concurrent req: %v", err)
				return
			}
			var body map[string]string
			_ = json.NewDecoder(resp.Body).Decode(&body)
			resp.Body.Close()
			mu.Lock()
			counts[body["backend"]]++
			mu.Unlock()
		}()
	}
	wg.Wait()

	for _, name := range []string{"b1", "b2", "b3"} {
		if counts[name] != 10 {
			t.Errorf("backend %s count = %d, want 10 (all=%v)", name, counts[name], counts)
		}
	}
}

func TestXForwardedHeaders(t *testing.T) {
	backend := newEchoServer(t, "b1")
	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/", Balancer: "round_robin", Backends: []string{backend.URL}},
		},
	})
	ps := httptest.NewServer(rt)
	defer ps.Close()

	req, _ := http.NewRequest(http.MethodGet, ps.URL+"/headers", nil)
	// Untrusted incoming X-Forwarded-For should be replaced by Rewrite + SetXForwarded.
	req.Header.Set("X-Forwarded-For", "1.2.3.4")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /headers: %v", err)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		resp.Body.Close()
		t.Fatalf("decode: %v", err)
	}
	resp.Body.Close()

	if body["x_forwarded_for"] == "" || body["x_forwarded_for"] == "1.2.3.4" {
		t.Errorf("X-Forwarded-For = %q, expected client IP replacing spoofed header", body["x_forwarded_for"])
	}
	if body["x_forwarded_host"] == "" {
		t.Errorf("expected X-Forwarded-Host to be set")
	}
	if body["x_forwarded_proto"] != "http" {
		t.Errorf("X-Forwarded-Proto = %q, want \"http\"", body["x_forwarded_proto"])
	}
}

func TestUpstreamTimeoutReturns504(t *testing.T) {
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
				Balancer:   "round_robin",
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
}

func TestUnreachableUpstreamReturns502(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Timeout:    config.Duration{Duration: 2 * time.Second},
				Balancer:   "round_robin",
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
}

func TestNewRouterRejectsEmptyBackends(t *testing.T) {
	_, err := NewRouter(&config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/api", Balancer: "round_robin"},
		},
	}, quietLogger())
	if err == nil {
		t.Fatal("expected error for empty backends, got nil")
	}
}

func TestTransportNoHardcodedResponseHeaderTimeout(t *testing.T) {
	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/", Balancer: "round_robin", Backends: []string{"http://127.0.0.1:9001"}},
		},
	})
	if rt.transport.ResponseHeaderTimeout != 0 {
		t.Fatalf("ResponseHeaderTimeout = %v, want 0", rt.transport.ResponseHeaderTimeout)
	}
}

func TestStripPrefixEncodedPath(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"path":        r.URL.Path,
			"request_uri": r.RequestURI,
		})
	}))
	defer backend.Close()

	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix:  "/api",
				StripPrefix: true,
				Balancer:    "round_robin",
				Backends:    []string{backend.URL},
			},
		},
	})

	tests := []struct {
		target         string
		wantPath       string
		wantRequestURI string
	}{
		{"/api/a%2Fb", "/a/b", "/a%2Fb"},
		{"/%61pi/users", "/users", "/users"},
	}

	for _, tc := range tests {
		req := httptest.NewRequest(http.MethodGet, "http://proxy.local"+tc.target, nil)
		rec := httptest.NewRecorder()
		rt.ServeHTTP(rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status = %d, want 200", tc.target, rec.Code)
		}
		var body map[string]string
		if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
			t.Fatalf("%s: decode: %v", tc.target, err)
		}
		if body["path"] != tc.wantPath || body["request_uri"] != tc.wantRequestURI {
			t.Errorf("%s: got path=%q request_uri=%q, want path=%q request_uri=%q",
				tc.target, body["path"], body["request_uri"], tc.wantPath, tc.wantRequestURI)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

type timeoutNetError struct{}

func (timeoutNetError) Error() string   { return "i/o timeout" }
func (timeoutNetError) Timeout() bool   { return true }
func (timeoutNetError) Temporary() bool { return true }

func TestNetworkTimeoutReturns504(t *testing.T) {
	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix: "/",
				Timeout:    config.Duration{Duration: 2 * time.Second},
				Balancer:   "round_robin",
				Backends:   []string{"http://127.0.0.1:9001"},
			},
		},
	})
	rt.routes[0].Backends[0].proxy.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, timeoutNetError{}
	})

	req := httptest.NewRequest(http.MethodGet, "http://proxy.local/slow", nil)
	rec := httptest.NewRecorder()
	rt.ServeHTTP(rec, req)

	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d, want 504", rec.Code)
	}
}
