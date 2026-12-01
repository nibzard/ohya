package hubsync

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestRetryPolicyWait(t *testing.T) {
	p := RetryPolicy{Base: 10 * time.Millisecond, Cap: 80 * time.Millisecond}
	for _, tc := range []struct {
		attempt int
		want    time.Duration
	}{
		{1, 10 * time.Millisecond},
		{2, 20 * time.Millisecond},
		{3, 40 * time.Millisecond},
		{4, 80 * time.Millisecond},
		{9, 80 * time.Millisecond},
	} {
		if got := p.Wait(tc.attempt); got != tc.want {
			t.Fatalf("Wait(%d) = %v; want %v", tc.attempt, got, tc.want)
		}
	}
	if got := (RetryPolicy{}).Wait(1); got != DefaultRetryBase {
		t.Fatalf("default Wait(1) = %v; want %v", got, DefaultRetryBase)
	}
	if got := (RetryPolicy{}).Wait(99); got != DefaultRetryCap {
		t.Fatalf("default Wait(99) = %v; want %v", got, DefaultRetryCap)
	}
}

func TestRetrySucceedsAfterTransientFailures(t *testing.T) {
	p := RetryPolicy{Base: time.Millisecond, Cap: 2 * time.Millisecond, Attempts: 4}
	calls := 0
	start := time.Now()
	err := Retry(context.Background(), p, nil, func() error {
		calls++
		if calls < 3 {
			return errors.New("transient")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("retry = %v", err)
	}
	if calls != 3 {
		t.Fatalf("calls = %d; want 3", calls)
	}
	if elapsed := time.Since(start); elapsed < 3*time.Millisecond/2 {
		t.Fatalf("retry skipped its backoff: %v", elapsed)
	}
}

var errPermanentTest = errors.New("permanent")

func TestRetryStopsOnPermanentError(t *testing.T) {
	p := RetryPolicy{Base: time.Millisecond, Cap: time.Millisecond, Attempts: 5}
	calls := 0
	permanent := func(err error) bool { return errors.Is(err, errPermanentTest) }
	err := Retry(context.Background(), p, permanent, func() error {
		calls++
		return errPermanentTest
	})
	if !errors.Is(err, errPermanentTest) {
		t.Fatalf("retry = %v; want the permanent error", err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d; want 1 (a permanent error never retries)", calls)
	}
}

func TestRetryExhaustsAndStopsOnCanceledContext(t *testing.T) {
	p := RetryPolicy{Base: time.Millisecond, Cap: time.Millisecond, Attempts: 2}
	calls := 0
	err := Retry(context.Background(), p, nil, func() error {
		calls++
		return errors.New("busy")
	})
	if err == nil || calls != 2 {
		t.Fatalf("exhausted retry = %v after %d calls", err, calls)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	calls = 0
	err = Retry(ctx, RetryPolicy{Base: time.Hour, Cap: time.Hour, Attempts: 9}, nil, func() error {
		calls++
		return errors.New("busy")
	})
	if err == nil || calls != 1 {
		t.Fatalf("canceled retry = %v after %d calls", err, calls)
	}

	ctx, cancel = context.WithCancel(context.Background())
	calls = 0
	go func() {
		time.Sleep(2 * time.Millisecond)
		cancel()
	}()
	start := time.Now()
	err = Retry(ctx, RetryPolicy{Base: 50 * time.Millisecond, Cap: 50 * time.Millisecond, Attempts: 9}, nil, func() error {
		calls++
		return errors.New("busy")
	})
	if err == nil || calls != 1 {
		t.Fatalf("mid-backoff cancel = %v after %d calls", err, calls)
	}
	if elapsed := time.Since(start); elapsed > 40*time.Millisecond {
		t.Fatalf("mid-backoff cancel slept %v", elapsed)
	}
}

func TestJitterWaitStaysBetweenHalfAndTheFullWait(t *testing.T) {
	for _, wait := range []time.Duration{time.Nanosecond, 7 * time.Millisecond, 100 * time.Millisecond, DefaultRetryCap} {
		low := wait / 2
		for i := 0; i < 200; i++ {
			if got := jitterWait(wait); got < low || got > wait {
				t.Fatalf("jitterWait(%v) = %v; want a wait in [%v, %v]", wait, got, low, wait)
			}
		}
	}
}

func TestJitterWaitSpreadsItsDelays(t *testing.T) {
	const wait = 100 * time.Millisecond
	seen := map[time.Duration]struct{}{}
	for i := 0; i < 64; i++ {
		seen[jitterWait(wait)] = struct{}{}
	}
	if len(seen) < 32 {
		t.Fatalf("64 jittered waits took %d distinct values; want a spread, not a fixed delay", len(seen))
	}
}

func TestRetryPolicyJitteredWait(t *testing.T) {
	p := RetryPolicy{Base: 100 * time.Millisecond, Cap: 400 * time.Millisecond}
	seen := map[time.Duration]struct{}{}
	for attempt := 1; attempt <= 3; attempt++ {
		full := p.Wait(attempt)
		for i := 0; i < 32; i++ {
			got := p.JitteredWait(attempt)
			if got < full/2 || got > full {
				t.Fatalf("JitteredWait(%d) = %v; want in [%v, %v]", attempt, got, full/2, full)
			}
			if attempt == 3 {
				seen[got] = struct{}{}
			}
		}
	}
	if len(seen) < 8 {
		t.Fatalf("32 JitteredWait(3) calls took %d distinct values; want a jittered spread", len(seen))
	}
}

func TestRetryWaitsAJitteredBackoff(t *testing.T) {
	const wait = 8 * time.Millisecond
	var gaps []time.Duration
	var last time.Time
	err := Retry(context.Background(), RetryPolicy{Base: wait, Cap: wait, Attempts: 9}, nil, func() error {
		now := time.Now()
		if !last.IsZero() {
			gaps = append(gaps, now.Sub(last))
		}
		last = now
		return errors.New("busy")
	})
	if err == nil || len(gaps) != 8 {
		t.Fatalf("retry = %v after %d backoffs; want exhaustion after 8 backoffs", err, len(gaps))
	}
	for i, gap := range gaps {
		if gap < wait/2 {
			t.Fatalf("backoff %d waited %v, under half of the %v policy wait", i, gap, wait)
		}
	}
	shortest, longest := gaps[0], gaps[0]
	for _, gap := range gaps[1:] {
		shortest = min(shortest, gap)
		longest = max(longest, gap)
	}
	if shortest > wait-500*time.Microsecond {
		t.Fatalf("every backoff waited about the full %v (shortest %v); want jitter", wait, shortest)
	}
	if longest > 10*wait {
		t.Fatalf("a backoff waited %v for a %v policy wait", longest, wait)
	}
}
