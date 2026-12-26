package proxy

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/iceyio/go-proxy-server/internal/config"
)

// Healthy reports whether the backend is currently eligible to receive traffic.
func (b *Backend) Healthy() bool {
	return b.healthy.Load()
}

func (b *Backend) recordFailure(unhealthyThreshold int) bool {
	b.healthMu.Lock()
	defer b.healthMu.Unlock()

	b.consecSuccesses = 0
	b.consecFailures++
	if b.healthy.Load() && b.consecFailures >= unhealthyThreshold {
		b.healthy.Store(false)
		return true
	}
	return false
}

func (b *Backend) recordProbeSuccess(healthyThreshold int) bool {
	b.healthMu.Lock()
	defer b.healthMu.Unlock()

	b.consecFailures = 0
	if b.healthy.Load() {
		return false
	}
	b.consecSuccesses++
	if b.consecSuccesses >= healthyThreshold {
		b.healthy.Store(true)
		b.consecSuccesses = 0
		return true
	}
	return false
}

func (b *Backend) recordTrafficSuccess() {
	b.healthMu.Lock()
	b.consecFailures = 0
	b.healthMu.Unlock()
}

func buildProbeURL(base *url.URL, path string) string {
	u := *base
	u.Path = path
	u.RawPath = ""
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

func (rt *Router) startHealthChecker(ctx context.Context, route *Route, hc *config.HealthCheckConfig) {
	client := &http.Client{
		Transport: rt.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	rt.wg.Add(1)
	go func() {
		defer rt.wg.Done()
		ticker := time.NewTicker(hc.Interval.Duration)
		defer ticker.Stop()

		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				var probeWG sync.WaitGroup
				for _, b := range route.Backends {
					probeWG.Add(1)
					go func(be *Backend) {
						defer probeWG.Done()
						probeCtx, cancel := context.WithTimeout(ctx, hc.Timeout.Duration)
						defer cancel()

						req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, buildProbeURL(be.URL, hc.Path), nil)
						if err != nil {
							if ctx.Err() != nil {
								return
							}
							if be.recordFailure(hc.UnhealthyThreshold) {
								rt.logger.Warn("backend marked unhealthy",
									"route", route.PathPrefix,
									"backend", be.RawURL,
									"reason", "active_probe",
									"err", err,
								)
							}
							return
						}

						resp, err := client.Do(req)
						if err == nil {
							_, _ = io.CopyN(io.Discard, resp.Body, 4096)
							resp.Body.Close()
						}
						if ctx.Err() != nil {
							return
						}

						if err == nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
							if be.recordProbeSuccess(hc.HealthyThreshold) {
								rt.logger.Info("backend marked healthy",
									"route", route.PathPrefix,
									"backend", be.RawURL,
									"status", resp.StatusCode,
								)
							}
							return
						}

						if be.recordFailure(hc.UnhealthyThreshold) {
							args := []any{
								"route", route.PathPrefix,
								"backend", be.RawURL,
								"reason", "active_probe",
							}
							if err != nil {
								args = append(args, "err", err)
							} else {
								args = append(args, "status", resp.StatusCode)
							}
							rt.logger.Warn("backend marked unhealthy", args...)
						}
					}(b)
				}
				probeWG.Wait()
			}
		}
	}()
}
