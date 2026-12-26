package proxy

import (
	"fmt"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/iceyio/go-proxy-server/internal/config"
)

// Balancer selects an upstream backend for a request and tracks in-flight load.
type Balancer interface {
	Acquire() (*Backend, bool)
	AcquireExcluding(excluded []*Backend) (*Backend, bool)
	Release(*Backend)
}

func newBalancer(name string, backends []*Backend) (Balancer, error) {
	switch name {
	case "", config.BalancerRoundRobin:
		return &roundRobinBalancer{backends: backends}, nil
	case config.BalancerLeastConn:
		return &leastConnBalancer{backends: backends}, nil
	default:
		return nil, fmt.Errorf("unsupported balancer %q", name)
	}
}

type roundRobinBalancer struct {
	backends []*Backend
	counter  atomic.Uint64
}

func (b *roundRobinBalancer) Acquire() (*Backend, bool) {
	return b.AcquireExcluding(nil)
}

func (b *roundRobinBalancer) AcquireExcluding(excluded []*Backend) (*Backend, bool) {
	n := len(b.backends)
	start := int((b.counter.Add(1) - 1) % uint64(n))
	for i := range n {
		cand := b.backends[(start+i)%n]
		if slices.Contains(excluded, cand) || !cand.Healthy() {
			continue
		}
		allowed, isProbe, _ := cand.allowCircuit()
		if !allowed {
			continue
		}
		cand.activeConns.Add(1)
		return cand, isProbe
	}
	return nil, false
}

func (b *roundRobinBalancer) Release(target *Backend) {
	if target != nil {
		target.activeConns.Add(-1)
	}
}

type leastConnBalancer struct {
	backends []*Backend
	mu       sync.Mutex
	offset   uint64
}

func (b *leastConnBalancer) Acquire() (*Backend, bool) {
	return b.AcquireExcluding(nil)
}

func (b *leastConnBalancer) AcquireExcluding(excluded []*Backend) (*Backend, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n := len(b.backends)
	start := int(b.offset % uint64(n))
	b.offset++

	var skipped []*Backend
	for range n {
		var best *Backend
		var bestConns int64
		for i := range n {
			cand := b.backends[(start+i)%n]
			if slices.Contains(excluded, cand) || slices.Contains(skipped, cand) {
				continue
			}
			if !cand.Healthy() || !cand.canTryCircuit() {
				continue
			}
			conns := cand.activeConns.Load()
			if best == nil || conns < bestConns {
				best = cand
				bestConns = conns
			}
		}
		if best == nil {
			return nil, false
		}
		allowed, isProbe, _ := best.allowCircuit()
		if allowed {
			best.activeConns.Add(1)
			return best, isProbe
		}
		skipped = append(skipped, best)
	}
	return nil, false
}

func (b *leastConnBalancer) Release(target *Backend) {
	if target != nil {
		target.activeConns.Add(-1)
	}
}
