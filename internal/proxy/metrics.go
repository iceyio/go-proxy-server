package proxy

import (
	"math"
	"slices"
	"sync"
	"time"
)

const latencyWindowSize = 64

type latencyTracker struct {
	mu      sync.Mutex
	samples [latencyWindowSize]int64
	count   int
	next    int
}

func (l *latencyTracker) record(d time.Duration) {
	l.mu.Lock()
	l.samples[l.next] = d.Nanoseconds()
	l.next = (l.next + 1) % latencyWindowSize
	if l.count < latencyWindowSize {
		l.count++
	}
	l.mu.Unlock()
}

func (l *latencyTracker) stats() (avgMS float64, p95MS float64) {
	l.mu.Lock()
	n := l.count
	if n == 0 {
		l.mu.Unlock()
		return 0, 0
	}
	var buf [latencyWindowSize]int64
	copy(buf[:n], l.samples[:n])
	l.mu.Unlock()

	var sum int64
	for i := range n {
		sum += buf[i]
	}
	avgMS = round2(float64(sum) / float64(n) / float64(time.Millisecond))

	sorted := buf[:n]
	slices.Sort(sorted)
	idx := int(math.Ceil(0.95*float64(n))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= n {
		idx = n - 1
	}
	p95MS = round2(float64(sorted[idx]) / float64(time.Millisecond))
	return avgMS, p95MS
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func (b *Backend) recordOutcome(dur time.Duration, isErr bool) {
	b.totalReqs.Add(1)
	if isErr {
		b.errorReqs.Add(1)
	}
	b.latency.record(dur)
}
