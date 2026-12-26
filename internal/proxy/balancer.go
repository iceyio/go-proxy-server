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
	idx := (b.counter.Add(1) - 1) % uint64(len(b.backends))
	target := b.backends[idx]
	target.activeConns.Add(1)
	return target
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

	best := b.backends[start]
	bestConns := best.activeConns.Load()
	for i := 1; i < n; i++ {
		cand := b.backends[(start+i)%n]
		if conns := cand.activeConns.Load(); conns < bestConns {
			best = cand
			bestConns = conns
		}
	}
	best.activeConns.Add(1)
	b.mu.Unlock()
	return best
}

func (b *leastConnBalancer) Release(target *Backend) {
	if target != nil {
		target.activeConns.Add(-1)
	}
}
