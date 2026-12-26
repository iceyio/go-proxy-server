package proxy

import (
	"sync"
	"time"

	"github.com/iceyio/go-proxy-server/internal/config"
)

// CircuitState represents the current state of a backend circuit breaker.
type CircuitState string

const (
	CircuitClosed   CircuitState = "closed"
	CircuitOpen     CircuitState = "open"
	CircuitHalfOpen CircuitState = "half_open"
)

type circuitBreaker struct {
	mu               sync.Mutex
	state            CircuitState
	failures         int
	halfOpenInFlight int
	halfOpenSuccess  int
	openedAt         time.Time
	failureThreshold int
	openTimeout      time.Duration
	halfOpenMaxReqs  int
	now              func() time.Time
}

func newCircuitBreaker(cfg *config.CircuitBreakerConfig) *circuitBreaker {
	failureThreshold := cfg.FailureThreshold
	if failureThreshold < 1 {
		failureThreshold = config.DefaultCircuitFailureThreshold
	}
	openTimeout := cfg.OpenTimeout.Duration
	if openTimeout <= 0 {
		openTimeout = config.DefaultCircuitOpenTimeout
	}
	halfOpenMaxReqs := cfg.HalfOpenMaxReqs
	if halfOpenMaxReqs < 1 {
		halfOpenMaxReqs = config.DefaultCircuitHalfOpenMaxReqs
	}
	return &circuitBreaker{
		state:            CircuitClosed,
		failureThreshold: failureThreshold,
		openTimeout:      openTimeout,
		halfOpenMaxReqs:  halfOpenMaxReqs,
		now:              time.Now,
	}
}

func (cb *circuitBreaker) State() CircuitState {
	cb.mu.Lock()
	state := cb.state
	cb.mu.Unlock()
	return state
}

func (cb *circuitBreaker) canTry() bool {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.state {
	case CircuitClosed:
		return true
	case CircuitOpen:
		return cb.now().Sub(cb.openedAt) >= cb.openTimeout
	case CircuitHalfOpen:
		return cb.halfOpenInFlight < cb.halfOpenMaxReqs
	default:
		return false
	}
}

func (cb *circuitBreaker) allow() (allowed bool, isProbe bool, transitionedTo CircuitState) {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	switch cb.state {
	case CircuitClosed:
		return true, false, ""
	case CircuitOpen:
		if cb.now().Sub(cb.openedAt) < cb.openTimeout {
			return false, false, ""
		}
		cb.state = CircuitHalfOpen
		cb.halfOpenInFlight = 1
		cb.halfOpenSuccess = 0
		return true, true, CircuitHalfOpen
	case CircuitHalfOpen:
		if cb.halfOpenInFlight >= cb.halfOpenMaxReqs {
			return false, false, ""
		}
		cb.halfOpenInFlight++
		return true, true, ""
	default:
		return false, false, ""
	}
}

func (cb *circuitBreaker) recordSuccess(isProbe bool) CircuitState {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if cb.state == CircuitClosed {
		cb.failures = 0
		return ""
	}
	if isProbe && cb.state == CircuitHalfOpen {
		if cb.halfOpenInFlight > 0 {
			cb.halfOpenInFlight--
		}
		cb.halfOpenSuccess++
		if cb.halfOpenSuccess >= cb.halfOpenMaxReqs {
			cb.state = CircuitClosed
			cb.failures = 0
			cb.halfOpenInFlight = 0
			cb.halfOpenSuccess = 0
			return CircuitClosed
		}
	}
	return ""
}

func (cb *circuitBreaker) recordFailure(isProbe bool) CircuitState {
	cb.mu.Lock()
	defer cb.mu.Unlock()

	if cb.state == CircuitClosed {
		cb.failures++
		if cb.failures >= cb.failureThreshold {
			cb.state = CircuitOpen
			cb.openedAt = cb.now()
			cb.failures = 0
			return CircuitOpen
		}
		return ""
	}
	if isProbe && cb.state == CircuitHalfOpen {
		cb.state = CircuitOpen
		cb.openedAt = cb.now()
		cb.failures = 0
		cb.halfOpenInFlight = 0
		cb.halfOpenSuccess = 0
		return CircuitOpen
	}
	return ""
}

func (cb *circuitBreaker) recordCancel(isProbe bool) {
	cb.mu.Lock()
	if isProbe && cb.state == CircuitHalfOpen && cb.halfOpenInFlight > 0 {
		cb.halfOpenInFlight--
	}
	cb.mu.Unlock()
}

// CircuitState returns the backend's circuit breaker state, or empty string if disabled.
func (b *Backend) CircuitState() CircuitState {
	if b.breaker == nil {
		return ""
	}
	return b.breaker.State()
}

func (b *Backend) canTryCircuit() bool {
	if b.breaker == nil {
		return true
	}
	return b.breaker.canTry()
}

func (b *Backend) allowCircuit() (allowed bool, isProbe bool, transitionedTo CircuitState) {
	if b.breaker == nil {
		return true, false, ""
	}
	return b.breaker.allow()
}
