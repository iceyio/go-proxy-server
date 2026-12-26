package admin

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/fxamacker/cbor/v2"
	"github.com/iceyio/go-proxy-server/internal/config"
	"github.com/iceyio/go-proxy-server/internal/proxy"
)

func sampleRouter(t *testing.T) *proxy.Router {
	t.Helper()
	cfg := &config.Config{
		Routes: []config.RouteConfig{
			{
				PathPrefix:  "/api",
				StripPrefix: true,
				Timeout:     config.Duration{Duration: 3 * time.Second},
				Balancer:    "round_robin",
				Backends:    []string{"http://127.0.0.1:9001", "http://127.0.0.1:9002"},
			},
			{
				PathPrefix: "/static",
				Timeout:    config.Duration{Duration: 5 * time.Second},
				Balancer:   "round_robin",
				Backends:   []string{"http://127.0.0.1:9003"},
			},
		},
	}
	rt, err := proxy.NewRouter(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("NewRouter: %v", err)
	}
	t.Cleanup(rt.Close)
	return rt
}

func TestHealthzNegotiation(t *testing.T) {
	h := NewHandler(sampleRouter(t))

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("json status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("json Content-Type = %q, want application/json", ct)
	}
	if vary := rec.Header().Get("Vary"); vary != "Accept" {
		t.Fatalf("json Vary = %q, want Accept", vary)
	}
	var jsonHealth HealthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &jsonHealth); err != nil {
		t.Fatalf("unmarshal json: %v", err)
	}

	req = httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("Accept", "application/cbor")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("cbor status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/cbor" {
		t.Fatalf("cbor Content-Type = %q, want application/cbor", ct)
	}
	if vary := rec.Header().Get("Vary"); vary != "Accept" {
		t.Fatalf("cbor Vary = %q, want Accept", vary)
	}
	var cborHealth HealthResponse
	if err := cbor.Unmarshal(rec.Body.Bytes(), &cborHealth); err != nil {
		t.Fatalf("unmarshal cbor: %v", err)
	}

	if jsonHealth != cborHealth || jsonHealth.Status != "ok" {
		t.Fatalf("mismatch: json=%+v cbor=%+v", jsonHealth, cborHealth)
	}
}

func TestRoutesNegotiation(t *testing.T) {
	h := NewHandler(sampleRouter(t))

	req := httptest.NewRequest(http.MethodGet, "/routes", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("unexpected json response: code=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if vary := rec.Header().Get("Vary"); vary != "Accept" {
		t.Fatalf("json Vary = %q, want Accept", vary)
	}
	var jsonSnap proxy.Snapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &jsonSnap); err != nil {
		t.Fatalf("unmarshal json: %v", err)
	}

	req = httptest.NewRequest(http.MethodGet, "/routes", nil)
	req.Header.Set("Accept", "application/cbor")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/cbor" {
		t.Fatalf("unexpected cbor response: code=%d ct=%q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if vary := rec.Header().Get("Vary"); vary != "Accept" {
		t.Fatalf("cbor Vary = %q, want Accept", vary)
	}
	var cborSnap proxy.Snapshot
	if err := cbor.Unmarshal(rec.Body.Bytes(), &cborSnap); err != nil {
		t.Fatalf("unmarshal cbor: %v", err)
	}

	if jsonSnap.TimestampMS <= 0 || cborSnap.TimestampMS <= 0 {
		t.Fatalf("expected positive TimestampMS, got json=%d cbor=%d", jsonSnap.TimestampMS, cborSnap.TimestampMS)
	}
	jsonSnap.TimestampMS, cborSnap.TimestampMS = 0, 0
	jsonSnap.UptimeSec, cborSnap.UptimeSec = 0, 0
	if !reflect.DeepEqual(jsonSnap, cborSnap) {
		t.Fatalf("decoded snapshots differ:\njson: %+v\ncbor: %+v", jsonSnap, cborSnap)
	}
	if len(jsonSnap.Routes) != 2 {
		t.Fatalf("got %d routes, want 2", len(jsonSnap.Routes))
	}
	if len(jsonSnap.Routes[1].Backends) != 2 {
		t.Fatalf("got %d backends for route %q, want 2", len(jsonSnap.Routes[1].Backends), jsonSnap.Routes[1].PathPrefix)
	}
	if jsonSnap.Routes[1].Backends[0].URL == "" {
		t.Fatalf("expected backend URL to be populated, got empty string")
	}
	if !jsonSnap.Routes[1].Backends[0].Healthy {
		t.Fatalf("expected backend to be healthy by default")
	}

	// q=0 falls back to json
	req = httptest.NewRequest(http.MethodGet, "/routes", nil)
	req.Header.Set("Accept", "application/cbor;q=0, application/json")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("q=0 Content-Type = %q, want application/json", ct)
	}
}

func TestDashboardServed(t *testing.T) {
	h := NewHandler(sampleRouter(t))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Fatalf("Content-Type = %q, want text/html", ct)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "go-proxy-server") || !strings.Contains(body, "/ws/metrics") {
		t.Fatal("dashboard HTML missing expected markers")
	}
}

func TestMetricsWebSocketCBOR(t *testing.T) {
	srv := httptest.NewServer(NewHandler(sampleRouter(t)))
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))

	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		t.Fatalf("rand: %v", err)
	}
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	req := "GET /ws/metrics?interval=100ms HTTP/1.1\r\n" +
		"Host: " + addr + "\r\n" +
		"Upgrade: websocket\r\n" +
		"Connection: Upgrade\r\n" +
		"Sec-WebSocket-Key: " + wsKey + "\r\n" +
		"Sec-WebSocket-Version: 13\r\n\r\n"
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatalf("write handshake: %v", err)
	}

	br := bufio.NewReader(conn)
	statusLine, err := br.ReadString('\n')
	if err != nil {
		t.Fatalf("read status line: %v", err)
	}
	if !strings.Contains(statusLine, "101 Switching Protocols") {
		t.Fatalf("status = %q, want 101 Switching Protocols", statusLine)
	}

	var accept string
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			t.Fatalf("read header: %v", err)
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		if k, v, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(k), "Sec-WebSocket-Accept") {
			accept = strings.TrimSpace(v)
		}
	}
	if want := computeWebSocketAccept(wsKey); accept != want {
		t.Fatalf("Sec-WebSocket-Accept = %q, want %q", accept, want)
	}

	var hdr [2]byte
	if _, err := io.ReadFull(br, hdr[:]); err != nil {
		t.Fatalf("read frame header: %v", err)
	}
	if opcode := hdr[0] & 0x0F; opcode != wsOpcodeBinary {
		t.Fatalf("opcode = 0x%x, want 0x02 (binary)", opcode)
	}
	payloadLen := int(hdr[1] & 0x7F)
	switch payloadLen {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			t.Fatalf("read ext16: %v", err)
		}
		payloadLen = int(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(br, ext[:]); err != nil {
			t.Fatalf("read ext64: %v", err)
		}
		payloadLen = int(binary.BigEndian.Uint64(ext[:]))
	}
	payload := make([]byte, payloadLen)
	if _, err := io.ReadFull(br, payload); err != nil {
		t.Fatalf("read payload: %v", err)
	}

	var snap proxy.Snapshot
	if err := cbor.Unmarshal(payload, &snap); err != nil {
		t.Fatalf("cbor unmarshal: %v", err)
	}
	if len(snap.Routes) != 2 || snap.TimestampMS <= 0 {
		t.Fatalf("unexpected snapshot: routes=%d timestamp_ms=%d", len(snap.Routes), snap.TimestampMS)
	}

	// masked close frame
	closeFrame := []byte{0x88, 0x80, 0x01, 0x02, 0x03, 0x04}
	if _, err := conn.Write(closeFrame); err != nil {
		t.Fatalf("write close frame: %v", err)
	}
}

func TestAcceptNegotiation(t *testing.T) {
	h := NewHandler(sampleRouter(t))

	tests := []struct {
		accept string
		wantCT string
	}{
		{"", "application/json"},
		{"*/*", "application/json"},
		{"application/cbor", "application/cbor"},
		{"application/cbor, */*", "application/cbor"},
		{"application/cbor, */*;q=0.8", "application/cbor"},
		{"application/cbor;q=0.5, */*;q=0.9", "application/json"},
		{"application/json;q=1.0, application/cbor;q=0.1", "application/json"},
		{"application/json;q=0.5, application/cbor;q=0.9", "application/cbor"},
		{"application/json, application/cbor", "application/json"},
		{"application/cbor;q=0, application/json", "application/json"},
		{"application/cbor;q=0.0000", "application/json"},
	}

	for _, tc := range tests {
		req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
		if tc.accept != "" {
			req.Header.Set("Accept", tc.accept)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if got := rec.Header().Get("Content-Type"); got != tc.wantCT {
			t.Errorf("Accept %q: Content-Type = %q, want %q", tc.accept, got, tc.wantCT)
		}
		if vary := rec.Header().Get("Vary"); vary != "Accept" {
			t.Errorf("Accept %q: Vary = %q, want Accept", tc.accept, vary)
		}
	}
}

func BenchmarkSnapshotEncoding(b *testing.B) {
	snap := proxy.Snapshot{
		Routes: []proxy.RouteSnapshot{
			{
				PathPrefix:  "/api",
				StripPrefix: true,
				TimeoutMS:   3000,
				Balancer:    "round_robin",
				Backends: []proxy.BackendSnapshot{
					{URL: "http://127.0.0.1:9001", ActiveConns: 3, Healthy: true, CircuitState: "closed"},
					{URL: "http://127.0.0.1:9002", ActiveConns: 1, Healthy: true, CircuitState: "closed"},
					{URL: "http://127.0.0.1:9003", ActiveConns: 2, Healthy: true, CircuitState: "closed"},
				},
			},
			{
				PathPrefix:  "/auth",
				StripPrefix: false,
				TimeoutMS:   2000,
				Balancer:    "round_robin",
				Backends: []proxy.BackendSnapshot{
					{URL: "http://127.0.0.1:9101", ActiveConns: 0, Healthy: true, CircuitState: "closed"},
					{URL: "http://127.0.0.1:9102", ActiveConns: 0, Healthy: true, CircuitState: "closed"},
				},
			},
		},
	}

	b.Run("JSON", func(b *testing.B) {
		data, err := json.Marshal(snap)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(len(data)), "bytes/msg")
		b.ResetTimer()
		for range b.N {
			raw, err := json.Marshal(snap)
			if err != nil {
				b.Fatal(err)
			}
			var out proxy.Snapshot
			if err := json.Unmarshal(raw, &out); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("CBOR", func(b *testing.B) {
		data, err := cbor.Marshal(snap)
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(len(data)), "bytes/msg")
		b.ResetTimer()
		for range b.N {
			raw, err := cbor.Marshal(snap)
			if err != nil {
				b.Fatal(err)
			}
			var out proxy.Snapshot
			if err := cbor.Unmarshal(raw, &out); err != nil {
				b.Fatal(err)
			}
		}
	})
}
