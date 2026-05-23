package voyage

import (
	"context"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// AIMD (additive-increase / multiplicative-decrease) parameters for the
// adaptive limiter. A stretch of unbroken success nudges the allowed rate up
// by aimdIncreaseStep, no more than once per aimdIncreaseInterval; every 429
// halves it. The result is a sawtooth that settles just under whichever
// ceiling binds first — Voyage caps both requests/min and tokens/min, and a
// 429 fires for either — without those numbers being configured.
const (
	aimdIncreaseStep     = rate.Limit(2)   // +2 requests/sec per interval
	aimdIncreaseInterval = 2 * time.Second // minimum spacing between increases
	aimdDecreaseFactor   = 0.5             // halve the rate on a 429
)

// AIMD bounds, in requests per minute. maxRPM is overridable per client
// (WithMaxRPM); start and min are fixed. The start is deliberately well
// below any Voyage tier so the first burst of a sync cannot trip the limit
// before the controller has a single response to learn from.
const (
	defaultMaxRPM = 2000 // Voyage Tier 1 ceiling; AIMD never probes above this
	aimdStartRPM  = 480
	aimdMinRPM    = 60
)

// rpmToLimit converts a requests-per-minute figure to the per-second
// rate.Limit unit the token-bucket limiter works in.
func rpmToLimit(rpm int) rate.Limit { return rate.Limit(rpm) / 60 }

// adaptiveLimiter paces outbound requests with an AIMD controller layered on
// a token-bucket limiter. wait blocks for a slot; onSuccess and onRateLimited
// feed response outcomes back so the rate converges on the server's real
// limit without that limit being known up front. All methods are safe for
// concurrent use.
type adaptiveLimiter struct {
	limiter *rate.Limiter

	mu           sync.Mutex
	current      rate.Limit
	minRate      rate.Limit
	maxRate      rate.Limit
	lastIncrease time.Time

	// now is the clock, kept as a field so tests can drive AIMD
	// transitions deterministically instead of sleeping.
	now func() time.Time
}

// newAdaptiveLimiter builds a limiter starting at start req/sec and confined
// to [minRate, maxRate]. The token-bucket burst is 1: requests are released
// one inter-arrival gap apart rather than in clumps, so a freshly started
// worker pool cannot synchronise into a burst that trips the very limit we
// are pacing under.
func newAdaptiveLimiter(start, minRate, maxRate rate.Limit) *adaptiveLimiter {
	if maxRate < minRate {
		maxRate = minRate
	}
	start = min(max(start, minRate), maxRate)
	l := &adaptiveLimiter{
		limiter: rate.NewLimiter(start, 1),
		current: start,
		minRate: minRate,
		maxRate: maxRate,
		now:     time.Now,
	}
	l.lastIncrease = l.now()
	return l
}

// wait blocks until the limiter admits one request or ctx is cancelled.
func (l *adaptiveLimiter) wait(ctx context.Context) error {
	return l.limiter.Wait(ctx)
}

// onSuccess records a 2xx response and additively increases the rate, but no
// more than once per aimdIncreaseInterval — successful responses arrive far
// faster than that, and ramping on every one would overshoot the ceiling.
func (l *adaptiveLimiter) onSuccess() {
	l.mu.Lock()
	defer l.mu.Unlock()

	if l.current >= l.maxRate {
		return
	}
	now := l.now()
	if now.Sub(l.lastIncrease) < aimdIncreaseInterval {
		return
	}
	l.current = min(l.maxRate, l.current+aimdIncreaseStep)
	l.lastIncrease = now
	l.limiter.SetLimit(l.current)
}

// onRateLimited records a 429 and multiplicatively decreases the rate. The
// increase clock is reset so the reduced rate holds for a full interval
// before the controller starts probing upward again.
func (l *adaptiveLimiter) onRateLimited() {
	l.mu.Lock()
	defer l.mu.Unlock()

	l.current = max(l.minRate, l.current*aimdDecreaseFactor)
	l.lastIncrease = l.now()
	l.limiter.SetLimit(l.current)
}

// retryAfterHeader reads a Retry-After response header — delta-seconds form
// or an HTTP-date — and returns fallback when it is absent or unparseable.
func retryAfterHeader(h http.Header, fallback time.Duration) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	if v == "" {
		return fallback
	}
	if secs, err := strconv.Atoi(v); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
		return 0
	}
	return fallback
}

// backoff returns an exponential delay for retry attempt n (0-based), capped
// at 30s. Equal jitter — half fixed, half random — keeps retries from many
// workers from resynchronising onto the same next attempt.
func backoff(attempt int) time.Duration {
	const (
		base       = 500 * time.Millisecond
		backoffMax = 30 * time.Second
	)
	d := base << attempt
	if d <= 0 || d > backoffMax {
		d = backoffMax
	}
	return d/2 + time.Duration(rand.Int64N(int64(d/2)+1))
}

// sleepCtx waits for d, returning early with ctx.Err() if ctx is cancelled.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
