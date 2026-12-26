package proxy

import (
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"

	"github.com/iceyio/go-proxy-server/internal/config"
)

// ReloadableRouter wraps a Router behind an atomic pointer so routing tables
// can be swapped at runtime without dropping in-flight requests.
type ReloadableRouter struct {
	current  atomic.Pointer[Router]
	reloadMu sync.Mutex
	logger   *slog.Logger
}

// NewReloadableRouter compiles the initial configuration into a ReloadableRouter.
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

// ServeHTTP dispatches the request to the currently active Router.
func (rr *ReloadableRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rr.current.Load().ServeHTTP(w, r)
}

// Snapshot returns the active Router's routing table snapshot.
func (rr *ReloadableRouter) Snapshot() Snapshot {
	return rr.current.Load().Snapshot()
}

// Reload compiles cfg into a new Router and atomically swaps it in.
// On error the currently active Router remains untouched.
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

// Close shuts down the currently active Router.
func (rr *ReloadableRouter) Close() {
	rr.reloadMu.Lock()
	defer rr.reloadMu.Unlock()

	if cur := rr.current.Load(); cur != nil {
		cur.Close()
	}
}
