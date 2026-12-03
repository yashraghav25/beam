package server

import (
	"math"
	"net/netip"
	"sync"
	"time"
)

// failLimiter is a token bucket per client that is charged ONLY for failed authentication.
//
// Why only failures: a correct client never pays anything, so a phone that sends 50 texts a
// minute is never throttled. Why at all: a 256-bit token cannot be brute-forced anyway, but the
// limiter stops a noisy LAN neighbour from filling the logs and burning CPU, and it is the
// pattern you'll reuse when a secret is weaker (a 6-digit pairing PIN in v1).
//
// Token bucket in one paragraph: each client has a bucket holding up to `burst` tokens. Each
// failure removes one. Tokens trickle back at one per `per`. Empty bucket => blocked until a
// token returns. With burst=5, per=12s: five quick failures, then one attempt every 12 seconds.
type failLimiter struct {
	mu       sync.Mutex
	buckets  map[string]*bucket
	overflow bucket // shared by all NEW clients once the table is full (see Fail)
	burst    float64
	per      time.Duration
	maxKeys  int
	now      func() time.Time // injectable so tests don't sleep
}

type bucket struct {
	tokens float64
	last   time.Time // when tokens was last brought up to date
}

func newFailLimiter(burst int, per time.Duration, maxKeys int, now func() time.Time) *failLimiter {
	return &failLimiter{
		buckets:  make(map[string]*bucket),
		overflow: bucket{tokens: float64(burst), last: now()},
		burst:    float64(burst),
		per:      per,
		maxKeys:  maxKeys,
		now:      now,
	}
}

// refill adds the tokens earned since b.last. Computing this lazily on access (instead of a
// timer that ticks every bucket) is what makes token buckets cheap: O(1) per request, no
// background goroutine. Caller must hold l.mu.
func (l *failLimiter) refill(b *bucket, now time.Time) {
	earned := now.Sub(b.last).Seconds() / l.per.Seconds()
	b.tokens = math.Min(l.burst, b.tokens+earned)
	b.last = now
}

// bucketFor returns the bucket that governs key, or nil if key has no failures on record.
// Caller must hold l.mu.
func (l *failLimiter) bucketFor(key string) *bucket {
	if b, ok := l.buckets[key]; ok {
		return b
	}
	if len(l.buckets) >= l.maxKeys {
		return &l.overflow
	}
	return nil
}

// Allow reports whether key may attempt to authenticate now; if not, how long until it may.
func (l *failLimiter) Allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	b := l.bucketFor(key)
	if b == nil {
		return true, 0
	}
	l.refill(b, l.now())
	if b.tokens >= 1 {
		return true, 0
	}
	wait := time.Duration((1 - b.tokens) * float64(l.per))
	return false, wait
}

// Fail charges one failed attempt to key.
func (l *failLimiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()

	b, ok := l.buckets[key]
	if !ok {
		if len(l.buckets) >= l.maxKeys {
			l.pruneLocked(now)
		}
		if len(l.buckets) >= l.maxKeys {
			// Table still full: someone is spraying from many addresses. Charge a shared bucket
			// rather than growing memory without bound. Clients already in the table keep their
			// own buckets, so a legitimate phone that has failed before isn't affected.
			b = &l.overflow
		} else {
			b = &bucket{tokens: l.burst, last: now}
			l.buckets[key] = b
		}
	}
	l.refill(b, now)
	b.tokens = math.Max(0, b.tokens-1)
}

// pruneLocked deletes buckets that have fully refilled: they carry no information, because a
// missing bucket and a full bucket mean the same thing. This bounds memory without a
// background janitor goroutine (which would need its own lifecycle and Stop method).
func (l *failLimiter) pruneLocked(now time.Time) {
	for k, b := range l.buckets {
		l.refill(b, now)
		if b.tokens >= l.burst {
			delete(l.buckets, k)
		}
	}
}

// limiterKey maps a client IP to the unit we rate-limit.
//
// IPv4: the full address. IPv6: the /64 prefix, because a single device is normally handed a
// whole /64 and can pick any of 2^64 addresses from it. Keying on the full IPv6 address would
// let one attacker get a fresh bucket on every attempt.
func limiterKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap() // "::ffff:192.168.1.5" is really an IPv4 client
	if addr.Is4() {
		return addr.String()
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return addr.String()
	}
	return p.String()
}
