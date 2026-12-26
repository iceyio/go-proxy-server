package proxy

import (
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/iceyio/go-proxy-server/internal/config"
)

// swaps routers atomically without dropping in-flight requests
type ReloadableRouter struct {
	current  atomic.Pointer[Router]
	reloadMu sync.Mutex
	logger   *slog.Logger
}

func NewReloadableRouter(cfg *config.Config, logger *slog.Logger) (*ReloadableRouter, error) {
	if logger == nil {
		logger = slog.Default()
	}
	rt, err := NewRouter(cfg, logger)
	if err != nil {
		return nil, err
	}
	rr := &ReloadableRouter{logger: logger}
	rr.current.Store(rt)
	return rr, nil
}

func (rr *ReloadableRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rr.current.Load().ServeHTTP(w, r)
}

func (rr *ReloadableRouter) Snapshot() Snapshot {
	return rr.current.Load().Snapshot()
}

// keeps current router on error
func (rr *ReloadableRouter) Reload(cfg *config.Config) error {
	rr.reloadMu.Lock()
	defer rr.reloadMu.Unlock()

	next, err := NewRouter(cfg, rr.logger)
	if err != nil {
		return err
	}
	old := rr.current.Swap(next)
	if old != nil {
		old.Close()
	}
	return nil
}

func (rr *ReloadableRouter) Close() {
	rr.reloadMu.Lock()
	defer rr.reloadMu.Unlock()

	if cur := rr.current.Load(); cur != nil {
		cur.Close()
	}
}
