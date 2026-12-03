package server

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// fakeClock lets tests move time forward instantly instead of sleeping.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 3, 22, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func TestLimiter_BurstThenBlockThenRefill(t *testing.T) {
	clk := newFakeClock()
	l := newFailLimiter(5, 12*time.Second, 100, clk.Now)

	for i := 1; i <= 5; i++ {
		if ok, _ := l.Allow("a"); !ok {
			t.Fatalf("attempt %d blocked, want allowed", i)
		}
		l.Fail("a")
	}
	ok, wait := l.Allow("a")
	if ok {
		t.Fatal("6th attempt allowed, want blocked")
	}
	if wait != 12*time.Second {
		t.Fatalf("wait = %v, want 12s", wait)
	}

	clk.Advance(6 * time.Second) // half a token: still blocked, wait shrinks
	if ok, wait := l.Allow("a"); ok || wait != 6*time.Second {
		t.Fatalf("after 6s: ok=%v wait=%v, want blocked with 6s left", ok, wait)
	}

	clk.Advance(6 * time.Second) // one full token earned
	if ok, _ := l.Allow("a"); !ok {
		t.Fatal("after 12s: want allowed")
	}
	l.Fail("a")
	if ok, _ := l.Allow("a"); ok {
		t.Fatal("one token spent: want blocked again")
	}
}

func TestLimiter_KeysAreIndependent(t *testing.T) {
	clk := newFakeClock()
	l := newFailLimiter(2, time.Minute, 100, clk.Now)
	l.Fail("a")
	l.Fail("a")
	if ok, _ := l.Allow("a"); ok {
		t.Fatal("a should be blocked")
	}
	if ok, _ := l.Allow("b"); !ok {
		t.Fatal("b must not be affected by a")
	}
}

func TestLimiter_MemoryIsBounded(t *testing.T) {
	clk := newFakeClock()
	l := newFailLimiter(1, time.Minute, 3, clk.Now)

	for i := 0; i < 10; i++ { // 10 different "attackers", table holds 3
		l.Fail(fmt.Sprintf("10.0.0.%d", i))
	}
	if n := len(l.buckets); n > 3 {
		t.Fatalf("table grew to %d, cap is 3", n)
	}
	// The 4th..10th attackers drained the shared overflow bucket, so a brand-new key is blocked...
	if ok, _ := l.Allow("10.0.0.99"); ok {
		t.Fatal("new key while table is full should use the drained overflow bucket")
	}
	// ...until time passes, buckets refill, and the next Fail prunes them.
	clk.Advance(time.Minute)
	l.Fail("10.0.0.50")
	if n := len(l.buckets); n != 1 {
		t.Fatalf("after refill+prune want 1 bucket, got %d", n)
	}
}

func TestLimiter_ConcurrentUseIsSafe(t *testing.T) {
	// Run with -race: this exists to let the race detector check the mutex.
	l := newFailLimiter(5, time.Second, 1000, time.Now)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				key := fmt.Sprintf("k%d", (g+i)%20)
				l.Allow(key)
				l.Fail(key)
			}
		}(g)
	}
	wg.Wait()
}

func TestLimiterKey(t *testing.T) {
	cases := map[string]string{
		"192.168.29.78":                  "192.168.29.78",
		"::ffff:192.168.29.78":           "192.168.29.78", // IPv4-mapped IPv6 is IPv4
		"2401:4900:1c2a:1234:aaaa::1":    "2401:4900:1c2a:1234::/64",
		"2401:4900:1c2a:1234:bbbb::9999": "2401:4900:1c2a:1234::/64", // same /64 => same bucket
		"not-an-ip":                      "not-an-ip",
	}
	for in, want := range cases {
		if got := limiterKey(in); got != want {
			t.Errorf("limiterKey(%q) = %q, want %q", in, got, want)
		}
	}
}
