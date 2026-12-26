package proxy

import (
	"fmt"
	"sync"
	"sync/atomic"

	"github.com/iceyio/go-proxy-server/internal/config"
)

// Balancer selects an upstream backend for a request and tracks in-flight load.
type Balancer interface {
	Acquire() *Backend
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

func (b *roundRobinBalancer) Acquire() *Backend {
	n := len(b.backends)
	start := int((b.counter.Add(1) - 1) % uint64(n))
	for i := range n {
		cand := b.backends[(start+i)%n]
		if cand.Healthy() {
			cand.activeConns.Add(1)
			return cand
		}
	}
	return nil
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

func (b *leastConnBalancer) Acquire() *Backend {
	b.mu.Lock()
	n := len(b.backends)
	start := int(b.offset % uint64(n))
	b.offset++

	var best *Backend
	var bestConns int64
	for i := range n {
		cand := b.backends[(start+i)%n]
		if !cand.Healthy() {
			continue
		}
		conns := cand.activeConns.Load()
		if best == nil || conns < bestConns {
			best = cand
			bestConns = conns
		}
	}
	if best != nil {
		best.activeConns.Add(1)
	}
	b.mu.Unlock()
	return best
}

func (b *leastConnBalancer) Release(target *Backend) {
	if target != nil {
		target.activeConns.Add(-1)
	}
}
