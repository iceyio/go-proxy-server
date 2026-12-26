package proxy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/iceyio/go-proxy-server/internal/config"
)

func writeSelfSignedCert(t *testing.T, commonName string) (certPath, keyPath string, pool *x509.CertPool) {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}

	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: commonName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}

	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}

	keyBytes, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}

	dir := t.TempDir()
	certPath = filepath.Join(dir, "cert.pem")
	keyPath = filepath.Join(dir, "key.pem")

	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes})

	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}

	pool = x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("failed to append cert to pool")
	}
	return certPath, keyPath, pool
}

func TestReloadableRouterZeroDowntimeSwap(t *testing.T) {
	started := make(chan struct{})
	releaseB1 := make(chan struct{})
	var once sync.Once

	b1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(started) })
		select {
		case <-releaseB1:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"backend": "b1"})
	}))
	defer b1.Close()

	b2 := newEchoServer(t, "b2")

	rr, err := NewReloadableRouter(&config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/", Balancer: config.BalancerRoundRobin, Backends: []string{b1.URL}},
		},
	}, quietLogger())
	if err != nil {
		t.Fatalf("NewReloadableRouter: %v", err)
	}
	t.Cleanup(rr.Close)

	ps := httptest.NewServer(rr)
	defer ps.Close()

	type result struct {
		status  int
		backend string
		err     error
	}
	inFlight := make(chan result, 1)
	go func() {
		resp, err := http.Get(ps.URL + "/slow")
		if err != nil {
			inFlight <- result{err: err}
			return
		}
		var body map[string]string
		err = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		inFlight <- result{status: resp.StatusCode, backend: body["backend"], err: err}
	}()

	<-started

	if err := rr.Reload(&config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/", Balancer: config.BalancerRoundRobin, Backends: []string{b2.URL}},
		},
	}); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	if got := rr.Snapshot().Routes[0].Backends[0].URL; got != b2.URL {
		t.Fatalf("snapshot backend = %q, want %q", got, b2.URL)
	}

	resp, err := http.Get(ps.URL + "/new")
	if err != nil {
		t.Fatalf("GET /new: %v", err)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		resp.Body.Close()
		t.Fatalf("decode /new: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || body["backend"] != "b2" {
		t.Fatalf("new req: status=%d backend=%q, want 200 b2", resp.StatusCode, body["backend"])
	}

	close(releaseB1)
	res := <-inFlight
	if res.err != nil || res.status != http.StatusOK || res.backend != "b1" {
		t.Fatalf("in-flight req failed: %+v", res)
	}
}

func TestReloadableRouterInvalidConfigKeepsCurrent(t *testing.T) {
	b1 := newEchoServer(t, "b1")
	rr, err := NewReloadableRouter(&config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/", Balancer: config.BalancerRoundRobin, Backends: []string{b1.URL}},
		},
	}, quietLogger())
	if err != nil {
		t.Fatalf("NewReloadableRouter: %v", err)
	}
	t.Cleanup(rr.Close)

	if err := rr.Reload(&config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/", Balancer: "invalid", Backends: []string{b1.URL}},
		},
	}); err == nil {
		t.Fatal("expected reload error for invalid balancer, got nil")
	}

	ps := httptest.NewServer(rr)
	defer ps.Close()

	resp, err := http.Get(ps.URL + "/check")
	if err != nil {
		t.Fatalf("GET /check: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

func TestReloadableRouterConcurrentRequestsAndReloads(t *testing.T) {
	b1 := newEchoServer(t, "b1")
	b2 := newEchoServer(t, "b2")

	rr, err := NewReloadableRouter(&config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/", Balancer: config.BalancerRoundRobin, Backends: []string{b1.URL}},
		},
	}, quietLogger())
	if err != nil {
		t.Fatalf("NewReloadableRouter: %v", err)
	}
	t.Cleanup(rr.Close)

	ps := httptest.NewServer(rr)
	defer ps.Close()

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			target := b1.URL
			if n%2 == 0 {
				target = b2.URL
			}
			_ = rr.Reload(&config.Config{
				Routes: []config.RouteConfig{
					{PathPrefix: "/", Balancer: config.BalancerRoundRobin, Backends: []string{target}},
				},
			})
		}(i)

		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(ps.URL + "/check")
			if err != nil {
				t.Errorf("concurrent GET: %v", err)
				return
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Errorf("concurrent status = %d, want 200", resp.StatusCode)
			}
		}()
	}
	wg.Wait()
}

func startTLSServer(t *testing.T, handler http.Handler, cs *CertStore) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	tlsLn := tls.NewListener(ln, cs.TLSConfig())
	srv := &http.Server{Handler: handler}
	go func() {
		_ = srv.Serve(tlsLn)
	}()
	t.Cleanup(func() { _ = srv.Close() })
	return "https://" + ln.Addr().String()
}

func TestTLSTerminationAndXForwardedProto(t *testing.T) {
	certPath, keyPath, pool := writeSelfSignedCert(t, "proxy-test")
	cs, err := NewCertStore(certPath, keyPath)
	if err != nil {
		t.Fatalf("NewCertStore: %v", err)
	}

	backend := newEchoServer(t, "b1")
	rt := mustRouter(t, &config.Config{
		Routes: []config.RouteConfig{
			{PathPrefix: "/", Balancer: config.BalancerRoundRobin, Backends: []string{backend.URL}},
		},
	})

	baseURL := startTLSServer(t, rt, cs)

	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool},
		},
	}

	resp, err := client.Get(baseURL + "/check")
	if err != nil {
		t.Fatalf("HTTPS GET: %v", err)
	}
	var body map[string]string
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		resp.Body.Close()
		t.Fatalf("decode: %v", err)
	}
	resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	if body["x_forwarded_proto"] != "https" {
		t.Fatalf("X-Forwarded-Proto = %q, want https", body["x_forwarded_proto"])
	}
}

func TestCertStoreHotReload(t *testing.T) {
	cert1, key1, pool1 := writeSelfSignedCert(t, "cert-v1")
	cert2, key2, pool2 := writeSelfSignedCert(t, "cert-v2")

	cs, err := NewCertStore(cert1, key1)
	if err != nil {
		t.Fatalf("NewCertStore: %v", err)
	}

	baseURL := startTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), cs)

	checkCN := func(pool *x509.CertPool, wantCN string) {
		t.Helper()
		client := &http.Client{
			Transport: &http.Transport{
				DisableKeepAlives: true,
				TLSClientConfig:   &tls.Config{RootCAs: pool},
			},
		}
		resp, err := client.Get(baseURL)
		if err != nil {
			t.Fatalf("GET (%s): %v", wantCN, err)
		}
		resp.Body.Close()
		if resp.TLS == nil || len(resp.TLS.PeerCertificates) == 0 {
			t.Fatalf("expected peer certificate for %s", wantCN)
		}
		if got := resp.TLS.PeerCertificates[0].Subject.CommonName; got != wantCN {
			t.Fatalf("CommonName = %q, want %q", got, wantCN)
		}
	}

	checkCN(pool1, "cert-v1")

	if err := cs.Reload(cert2, key2); err != nil {
		t.Fatalf("Reload: %v", err)
	}

	checkCN(pool2, "cert-v2")
}

func TestCertStoreReloadInvalidPreservesCurrent(t *testing.T) {
	cert1, key1, pool1 := writeSelfSignedCert(t, "cert-v1")
	cs, err := NewCertStore(cert1, key1)
	if err != nil {
		t.Fatalf("NewCertStore: %v", err)
	}

	if err := cs.Reload(filepath.Join(t.TempDir(), "missing.pem"), key1); err == nil {
		t.Fatal("expected error reloading missing cert, got nil")
	}

	baseURL := startTLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), cs)

	client := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool1},
		},
	}
	resp, err := client.Get(baseURL)
	if err != nil {
		t.Fatalf("GET after failed reload: %v", err)
	}
	resp.Body.Close()
	if got := resp.TLS.PeerCertificates[0].Subject.CommonName; got != "cert-v1" {
		t.Fatalf("CommonName = %q, want cert-v1", got)
	}
}
