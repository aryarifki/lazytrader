package stockbit

import (
	"context"
	"math/rand"
	"sync"
	"time"
)

// Limiter is a token-bucket rate limiter (burst 1) mirroring broker_api._acquire_token.
type Limiter struct {
	mu     sync.Mutex
	rate   float64 // tokens per second
	burst  float64
	tokens float64
	last   time.Time
}

func NewLimiter(reqPerMinute float64) *Limiter {
	if reqPerMinute <= 0 {
		reqPerMinute = 90
	}
	return &Limiter{
		rate:   reqPerMinute / 60.0,
		burst:  1.0,
		tokens: 1.0,
		last:   time.Now(),
	}
}

// Rate returns the current limit in requests per minute.
func (l *Limiter) Rate() float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.rate * 60.0
}

// SetRate adjusts the limit dynamically (adaptive throttle response).
func (l *Limiter) SetRate(reqPerMinute float64) {
	if reqPerMinute <= 0 {
		return
	}
	l.mu.Lock()
	l.rate = reqPerMinute / 60.0
	l.mu.Unlock()
}

// Acquire blocks until a token is available or ctx is cancelled.
func (l *Limiter) Acquire(ctx context.Context) error {
	l.mu.Lock()
	now := time.Now()
	elapsed := now.Sub(l.last).Seconds()
	l.tokens += elapsed * l.rate
	if l.tokens > l.burst {
		l.tokens = l.burst
	}
	l.last = now
	var wait time.Duration
	if l.tokens < 1.0 {
		wait = time.Duration((1.0 - l.tokens) / l.rate * float64(time.Second))
		l.last = now.Add(wait)
		l.tokens = 0
	} else {
		l.tokens -= 1.0
	}
	l.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	// Token already reserved (last moved forward); sleep once like the Python
	// limiter. Looping here would re-read a future timestamp and spiral.
	jitter := time.Duration(float64(wait) * (0.8 + rand.Float64()*0.4))
	t := time.NewTimer(jitter)
	select {
	case <-ctx.Done():
		t.Stop()
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Cooldown tracks the silent-throttle pause for the marketdetectors endpoint.
type Cooldown struct {
	mu    sync.Mutex
	until time.Time
}

func (c *Cooldown) Active() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Before(c.until)
}

func (c *Cooldown) Set(d time.Duration) {
	c.mu.Lock()
	c.until = time.Now().Add(d)
	c.mu.Unlock()
}

func (c *Cooldown) Remaining() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := time.Until(c.until)
	if d < 0 {
		return 0
	}
	return d
}

// CircuitBreaker trips after two consecutive severe-throttle batches, then
// early-stops after a second occurrence following cooldown.
type CircuitBreaker struct {
	mu        sync.Mutex
	severe    int
	trips     int
	earlyStop bool
}

// Observe records a batch result. Returns "cooldown", "early_stop" or "".
func (cb *CircuitBreaker) Observe(throttlePct, yieldPct float64) string {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	if throttlePct > 60.0 || yieldPct < 10.0 {
		cb.severe++
	} else {
		cb.severe = 0
	}
	if cb.severe >= 2 && cb.trips == 0 {
		cb.trips++
		cb.severe = 0
		return "cooldown"
	}
	if cb.severe >= 2 && cb.trips >= 1 {
		cb.earlyStop = true
		return "early_stop"
	}
	return ""
}

func (cb *CircuitBreaker) EarlyStopped() bool {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	return cb.earlyStop
}

// AdjustRate lowers the rate 30% when throttle >10% (floor 45 req/min) and
// recovers +25% when throttle <5% — port of _adjust_rate_limit_for_batch.
func AdjustRate(current, initial, throttlePct float64) float64 {
	floor := 45.0
	if initial < floor {
		floor = initial
	}
	if throttlePct > 10.0 {
		return maxFloat(floor, current*0.7)
	}
	if throttlePct < 5.0 && current < initial {
		return minFloat(initial, current*1.25)
	}
	return current
}

func maxFloat(a, b float64) float64 {
	if a > b {
		return a
	}
	return b
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
