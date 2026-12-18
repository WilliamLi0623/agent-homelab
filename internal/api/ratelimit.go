package api

import (
	"net/http"
	"sync"
	"time"
)

type rateClass int

const (
	rateClassReadCancel rateClass = iota
	rateClassWriteDispatch
)

// PrincipalRateLimitConfig bounds request rates and concurrent in-flight
// calls per authenticated principal, isolating write/dispatch traffic from
// read-back and cancellation headroom.
type PrincipalRateLimitConfig struct {
	ReadCancelRate         float64
	ReadCancelBurst        int
	ReadCancelMaxInFlight  int
	WriteDispatchRate      float64
	WriteDispatchBurst     int
	WriteDispatchMaxInFlight int
}

// DefaultPrincipalRateLimitConfig returns production defaults that preserve
// read and cancellation headroom even when write/dispatch traffic is throttled.
func DefaultPrincipalRateLimitConfig() PrincipalRateLimitConfig {
	return PrincipalRateLimitConfig{
		ReadCancelRate:           60,
		ReadCancelBurst:          120,
		ReadCancelMaxInFlight:    32,
		WriteDispatchRate:        20,
		WriteDispatchBurst:       40,
		WriteDispatchMaxInFlight: 16,
	}
}

type tokenBucketState struct {
	tokens   float64
	lastTime time.Time
	inFlight int
}

type principalRateLimiter struct {
	mu      sync.Mutex
	cfg     PrincipalRateLimitConfig
	now     func() time.Time
	buckets map[principalRateKey]*tokenBucketState
}

type principalRateKey struct {
	principal string
	class     rateClass
}

func newPrincipalRateLimiter(cfg PrincipalRateLimitConfig) *principalRateLimiter {
	if cfg.ReadCancelRate <= 0 {
		cfg.ReadCancelRate = 60
	}
	if cfg.ReadCancelBurst < 1 {
		cfg.ReadCancelBurst = 120
	}
	if cfg.ReadCancelMaxInFlight < 1 {
		cfg.ReadCancelMaxInFlight = 32
	}
	if cfg.WriteDispatchRate <= 0 {
		cfg.WriteDispatchRate = 20
	}
	if cfg.WriteDispatchBurst < 1 {
		cfg.WriteDispatchBurst = 40
	}
	if cfg.WriteDispatchMaxInFlight < 1 {
		cfg.WriteDispatchMaxInFlight = 16
	}
	return &principalRateLimiter{
		cfg:     cfg,
		now:     time.Now,
		buckets: make(map[principalRateKey]*tokenBucketState),
	}
}

func rateClassFor(scope string) rateClass {
	if scope == "read" || scope == "task-cancel" {
		return rateClassReadCancel
	}
	return rateClassWriteDispatch
}

func (l *principalRateLimiter) limitsFor(class rateClass) (rate float64, burst, maxInFlight int) {
	if class == rateClassReadCancel {
		return l.cfg.ReadCancelRate, l.cfg.ReadCancelBurst, l.cfg.ReadCancelMaxInFlight
	}
	return l.cfg.WriteDispatchRate, l.cfg.WriteDispatchBurst, l.cfg.WriteDispatchMaxInFlight
}

func (l *principalRateLimiter) allow(principal string, class rateClass) (func(), bool) {
	if l == nil {
		return func() {}, true
	}
	rate, burst, maxInFlight := l.limitsFor(class)
	key := principalRateKey{principal: principal, class: class}

	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	state, ok := l.buckets[key]
	if !ok {
		state = &tokenBucketState{tokens: float64(burst), lastTime: now}
		l.buckets[key] = state
	} else if now.After(state.lastTime) {
		elapsed := now.Sub(state.lastTime).Seconds()
		state.tokens += elapsed * rate
		if state.tokens > float64(burst) {
			state.tokens = float64(burst)
		}
		state.lastTime = now
	}

	if state.inFlight >= maxInFlight || state.tokens < 1.0 {
		return nil, false
	}
	state.tokens -= 1.0
	state.inFlight++
	released := false
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		if released {
			return
		}
		released = true
		if state.inFlight > 0 {
			state.inFlight--
		}
	}, true
}

// EnablePrincipalRateLimits activates per-principal rate limiting and bounded
// concurrency on ordinary Controller routes, preserving read/cancel headroom.
func (s *Server) EnablePrincipalRateLimits(cfg PrincipalRateLimitConfig) {
	s.rateLimiter = newPrincipalRateLimiter(cfg)
}

func writeRateLimited(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "1")
	writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
}
