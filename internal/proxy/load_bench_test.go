package proxy

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/iceyio/go-proxy-server/internal/config"
)

func BenchmarkProxyServeHTTP(b *testing.B) {
	okTransport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     make(http.Header),
			Body:       http.NoBody,
			Request:    req,
		}, nil
	})

	for _, balancer := range []string{config.BalancerRoundRobin, config.BalancerLeastConn} {
		b.Run(balancer, func(b *testing.B) {
			rt, err := NewRouter(&config.Config{
				Routes: []config.RouteConfig{
					{
						PathPrefix: "/api",
						Balancer:   balancer,
						Backends:   []string{"http://127.0.0.1:9001", "http://127.0.0.1:9002", "http://127.0.0.1:9003"},
						CircuitBreaker: &config.CircuitBreakerConfig{
							FailureThreshold: 5,
							HalfOpenMaxReqs:  1,
						},
					},
				},
			}, quietLogger())
			if err != nil {
				b.Fatal(err)
			}
			defer rt.Close()

			for _, be := range rt.routes[0].Backends {
				be.proxy.Transport = okTransport
			}

			b.ResetTimer()
			b.RunParallel(func(pb *testing.PB) {
				for pb.Next() {
					req := httptest.NewRequest(http.MethodGet, "http://proxy.local/api/items", nil)
					rec := httptest.NewRecorder()
					rt.ServeHTTP(rec, req)
					if rec.Code != http.StatusOK {
						b.Fatalf("status = %d, want 200", rec.Code)
					}
				}
			})
		})
	}
}
