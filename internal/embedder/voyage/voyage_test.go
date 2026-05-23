package voyage

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/goleak"
	"golang.org/x/sync/errgroup"
)

func TestMain(m *testing.M) {
	goleak.VerifyTestMain(m)
}

// testClient builds a Client aimed at srvURL with a short-timeout, no-keepalive
// HTTP client so tests stay fast and leave no lingering connection goroutines.
func testClient(t *testing.T, srvURL string, opts ...Option) *Client {
	t.Helper()
	base := []Option{
		WithEndpoint(srvURL),
		WithHTTPClient(&http.Client{
			Timeout:   10 * time.Second,
			Transport: &http.Transport{DisableKeepAlives: true},
		}),
	}
	c, err := New("test-key", append(base, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// writeEmbeddings writes a well-formed embeddings response with n zero vectors.
func writeEmbeddings(w http.ResponseWriter, n int) {
	data := make([]map[string]any, n)
	for i := range n {
		data[i] = map[string]any{
			"embedding": make([]float32, defaultDims),
			"index":     i,
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func TestAdaptiveLimiterAIMD(t *testing.T) {
	clock := time.Unix(1000, 0)
	l := newAdaptiveLimiter(rpmToLimit(600), rpmToLimit(60), rpmToLimit(6000))
	l.now = func() time.Time { return clock }
	l.lastIncrease = clock

	start := l.current // 600 RPM -> 10 req/s

	// A success before the interval elapses must not change the rate.
	l.onSuccess()
	if l.current != start {
		t.Fatalf("rate rose before the increase interval: got %v, want %v", l.current, start)
	}

	// After the interval, a success additively increases the rate.
	clock = clock.Add(aimdIncreaseInterval + time.Second)
	l.onSuccess()
	if want := start + aimdIncreaseStep; l.current != want {
		t.Fatalf("after interval: rate = %v, want %v", l.current, want)
	}

	// A 429 multiplicatively decreases (halves) the rate.
	raised := l.current
	l.onRateLimited()
	if want := raised * aimdDecreaseFactor; l.current != want {
		t.Fatalf("after 429: rate = %v, want %v", l.current, want)
	}

	// Repeated 429s settle at the floor, never below it.
	for range 20 {
		l.onRateLimited()
	}
	if l.current != l.minRate {
		t.Fatalf("rate did not settle at floor: got %v, min %v", l.current, l.minRate)
	}

	// Repeated successes settle at the ceiling, never above it.
	for range 200 {
		clock = clock.Add(aimdIncreaseInterval + time.Second)
		l.onSuccess()
	}
	if l.current != l.maxRate {
		t.Fatalf("rate did not settle at ceiling: got %v, max %v", l.current, l.maxRate)
	}
}

func TestEmbedRetriesOn429(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "0") // retry immediately, keep the test fast
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"detail":"rate limit exceeded"}`))
			return
		}
		writeEmbeddings(w, 1)
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	out, err := c.Embed(context.Background(), []string{"hello"}, "document")
	if err != nil {
		t.Fatalf("Embed after retry: %v", err)
	}
	if len(out) != 1 {
		t.Fatalf("got %d embeddings, want 1", len(out))
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("server saw %d calls, want 2 (one 429, one success)", got)
	}
}

func TestEmbedDoesNotRetryClientError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"detail":"bad input"}`))
	}))
	defer srv.Close()

	c := testClient(t, srv.URL)
	if _, err := c.Embed(context.Background(), []string{"x"}, "document"); err == nil {
		t.Fatal("Embed: expected an error for a 400 response")
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("server saw %d calls, want 1 (a 400 must not be retried)", got)
	}
}

func TestEmbedConcurrent(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		writeEmbeddings(w, 1)
	}))
	defer srv.Close()

	// Override the limiter with a very high fixed rate: the point here is to
	// exercise the shared limiter from many goroutines under -race, not to
	// measure pacing.
	c := testClient(t, srv.URL)
	c.limiter = newAdaptiveLimiter(rpmToLimit(600000), rpmToLimit(600000), rpmToLimit(600000))

	const n = 64
	var g errgroup.Group
	for range n {
		g.Go(func() error {
			out, err := c.Embed(context.Background(), []string{"x"}, "document")
			if err != nil {
				return err
			}
			if len(out) != 1 {
				return fmt.Errorf("got %d embeddings, want 1", len(out))
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatalf("concurrent Embed: %v", err)
	}
	if got := calls.Load(); got != n {
		t.Fatalf("server saw %d calls, want %d", got, n)
	}
}

func TestEmbedRespectsLimiterRate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeEmbeddings(w, 1)
	}))
	defer srv.Close()

	// Pin the limiter to a fixed 100 req/s (min == max, so AIMD can't move
	// it). With a burst of 1, n requests can complete no faster than
	// (n-1)/100 seconds however quickly the server replies.
	const ratePerSec = 100
	c := testClient(t, srv.URL)
	c.limiter = newAdaptiveLimiter(ratePerSec, ratePerSec, ratePerSec)

	const n = 20
	start := time.Now()
	var g errgroup.Group
	for range n {
		g.Go(func() error {
			_, err := c.Embed(context.Background(), []string{"x"}, "document")
			return err
		})
	}
	if err := g.Wait(); err != nil {
		t.Fatalf("Embed: %v", err)
	}

	elapsed := time.Since(start)
	floor := time.Duration(n-1) * time.Second / ratePerSec
	if elapsed < floor {
		t.Fatalf("%d requests took %v, faster than the %v the limiter permits", n, elapsed, floor)
	}
}

func TestRetryAfterHeader(t *testing.T) {
	const fallback = 7 * time.Second
	header := func(v string) http.Header {
		h := http.Header{}
		if v != "" {
			h.Set("Retry-After", v)
		}
		return h
	}
	cases := []struct {
		name string
		in   http.Header
		want time.Duration
	}{
		{"absent falls back", header(""), fallback},
		{"delta seconds", header("3"), 3 * time.Second},
		{"zero seconds", header("0"), 0},
		{"unparseable falls back", header("soon"), fallback},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := retryAfterHeader(tc.in, fallback); got != tc.want {
				t.Errorf("retryAfterHeader = %v, want %v", got, tc.want)
			}
		})
	}
}
