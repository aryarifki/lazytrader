package stockbit

import (
	"context"
	"testing"
	"time"
)

func TestLimiterRate(t *testing.T) {
	l := NewLimiter(90)
	if got := l.Rate(); got != 90 {
		t.Fatalf("rate = %v", got)
	}
	l.SetRate(45)
	if got := l.Rate(); got != 45 {
		t.Fatalf("rate after set = %v", got)
	}
	// invalid rate keeps the previous value
	l.SetRate(0)
	if got := l.Rate(); got != 45 {
		t.Fatalf("rate after invalid set = %v", got)
	}
}

func TestLimiterAcquireSpacing(t *testing.T) {
	l := NewLimiter(600) // 10 req/s -> ~100ms spacing
	start := time.Now()
	for i := 0; i < 3; i++ {
		if err := l.Acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	elapsed := time.Since(start)
	if elapsed < 150*time.Millisecond {
		t.Fatalf("limiter too fast: %v", elapsed)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("limiter too slow: %v", elapsed)
	}
}

func TestLimiterRespectsContext(t *testing.T) {
	l := NewLimiter(6) // 10s spacing after first token
	if err := l.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := l.Acquire(ctx); err == nil {
		t.Fatal("expected context deadline on second acquire")
	}
}

func TestCooldown(t *testing.T) {
	var c Cooldown
	if c.Active() {
		t.Fatal("fresh cooldown must be inactive")
	}
	c.Set(150 * time.Millisecond)
	if !c.Active() {
		t.Fatal("cooldown must be active")
	}
	if r := c.Remaining(); r <= 0 || r > 150*time.Millisecond {
		t.Fatalf("remaining = %v", r)
	}
	time.Sleep(180 * time.Millisecond)
	if c.Active() {
		t.Fatal("cooldown must expire")
	}
	if c.Remaining() != 0 {
		t.Fatalf("remaining after expiry = %v", c.Remaining())
	}
}

func TestCircuitBreaker(t *testing.T) {
	var cb CircuitBreaker
	if got := cb.Observe(70, 50); got != "" {
		t.Fatalf("first severe = %q", got)
	}
	if got := cb.Observe(70, 50); got != "cooldown" {
		t.Fatalf("second severe = %q", got)
	}
	if cb.EarlyStopped() {
		t.Fatal("must not early-stop before cooldown pass")
	}
	if got := cb.Observe(70, 50); got != "" {
		t.Fatalf("reset after cooldown = %q", got)
	}
	if got := cb.Observe(70, 50); got != "early_stop" {
		t.Fatalf("severe after cooldown = %q", got)
	}
	if !cb.EarlyStopped() {
		t.Fatal("early stop flag not set")
	}
}

func approx(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 1e-9
}

func TestAdjustRate(t *testing.T) {
	if got := AdjustRate(90, 90, 20); !approx(got, 63) {
		t.Fatalf("reduce = %v", got)
	}
	if got := AdjustRate(63, 90, 2); !approx(got, 78.75) {
		t.Fatalf("recover = %v", got)
	}
	if got := AdjustRate(45, 90, 50); !approx(got, 45) {
		t.Fatalf("floor = %v", got)
	}
	if got := AdjustRate(90, 90, 7); !approx(got, 90) {
		t.Fatalf("neutral = %v", got)
	}
}
