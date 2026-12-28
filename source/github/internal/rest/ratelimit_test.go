package rest

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestWhatIsARateLimit(t *testing.T) {
	const (
		secondary = `{"message":"You have exceeded a Secondary Rate Limit."}`
		remaining = "X-RateLimit-Remaining"
		reset     = "X-RateLimit-Reset"
	)

	at := func(d time.Duration) string { return strconv.FormatInt(testStart().Add(d).Unix(), 10) }
	date := testStart().Add(90 * time.Second).Format(http.TimeFormat)
	past := testStart().Add(-90 * time.Second).Format(http.TimeFormat)

	tests := map[string]struct {
		answer http.HandlerFunc
		// wait is the time to RetryAt, 0 for an answer that is no rate limit.
		wait      time.Duration
		secondary bool
	}{
		"403 with Retry-After":                {answer(403, "", "Retry-After", "30"), 30 * time.Second, true},
		"403 with a Retry-After date":         {answer(403, "", "Retry-After", date), 90 * time.Second, true},
		"403 with a huge Retry-After":         {answer(403, "", "Retry-After", "99999999999999999999"), 9223372036 * time.Second, true},
		"403 with nothing remaining":          {answer(403, "", remaining, "0", reset, at(20*time.Minute)), 20 * time.Minute, false},
		"403 with nothing remaining, no time": {answer(403, "", remaining, "0"), time.Minute, false},
		"403 naming a secondary limit":        {answer(403, secondary, remaining, "50", reset, at(time.Hour)), time.Minute, true},
		"403 with both times":                 {answer(403, "", "Retry-After", "30", remaining, "0", reset, at(time.Hour)), 30 * time.Second, false},
		"403 with a broken Retry-After":       {answer(403, "", "Retry-After", "soon", remaining, "0", reset, at(time.Hour)), time.Hour, false},
		"403 with a past Retry-After date":    {answer(403, "", "Retry-After", past), time.Second, true},
		"403 with a huge reset":               {answer(403, "", remaining, "0", reset, "9223372036854775807"), time.Unix(9223372036, 0).Sub(testStart()), false},
		"429 alone":                           {answer(429, ""), time.Minute, true},
		"429 with a broken Retry-After":       {answer(429, "", "Retry-After", "-5"), time.Minute, true},
		"429 with nothing remaining":          {answer(429, "", remaining, "0", reset, at(time.Hour)), time.Hour, false},

		"403 alone":                          {answer(403, `{"message":"Resource not accessible"}`), 0, false},
		"403 with requests remaining":        {answer(403, "", remaining, "1", reset, at(time.Hour)), 0, false},
		"403 with only a broken Retry-After": {answer(403, "", "Retry-After", "soon"), 0, false},
		"503 with Retry-After":               {answer(503, secondary, "Retry-After", "30", remaining, "0"), 0, false},
		"401 with Retry-After":               {answer(401, secondary, "Retry-After", "30", remaining, "0"), 0, false},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, dated(testStart(), tt.answer))
			c := newClient(t, s.URL, WithClock(newSleepClock()), WithRateLimitCeiling(0))

			_, err := c.Write(t.Context(), Request{Method: "POST", Path: "/x"})

			var limit *RateLimitError

			switch isLimit := errors.As(err, &limit); {
			case err == nil || isLimit != (tt.wait > 0):
				t.Fatalf("err = %v", err)
			case isLimit && (!limit.RetryAt.Equal(testStart().Add(tt.wait)) || limit.Secondary != tt.secondary):
				t.Errorf("limit = %+v, want the wait %v", limit, tt.wait)
			}
		})
	}
}

// dated responds as next does, with at as the Date. A zero at sends no Date.
func dated(at time.Time, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if at.IsZero() {
			w.Header()["Date"] = nil
		} else {
			w.Header().Set("Date", at.Format(http.TimeFormat))
		}

		next(w, r)
	}
}

func TestNamedTimeCountsFromTheDateOfTheAnswer(t *testing.T) {
	reset := func(at time.Time) http.HandlerFunc {
		return answer(403, "", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", strconv.FormatInt(at.Unix(), 10))
	}
	after := func(code int, at time.Time) http.HandlerFunc {
		return answer(code, "", "Retry-After", at.Format(http.TimeFormat))
	}
	start := testStart()
	behind, ahead := start.Add(-5*time.Minute), start.Add(5*time.Minute)

	tests := map[string]struct {
		answer http.HandlerFunc
		wait   time.Duration
	}{
		"reset, host clock ahead":        {dated(behind, reset(behind.Add(30*time.Second))), 30 * time.Second},
		"reset, host clock behind":       {dated(ahead, reset(ahead.Add(30*time.Second))), 30 * time.Second},
		"Retry-After, host clock ahead":  {dated(behind, after(429, behind.Add(30*time.Second))), 30 * time.Second},
		"Retry-After, host clock behind": {dated(ahead, after(429, ahead.Add(30*time.Second))), 30 * time.Second},
		"reset at the Date":              {dated(start, reset(start)), time.Second},
		"reset before the Date":          {dated(start, reset(start.Add(-time.Hour))), time.Second},
		"503, host clock ahead":          {dated(behind, after(503, behind.Add(30*time.Second))), 30 * time.Second},
		"503 with a past Retry-After":    {dated(start, after(503, start.Add(-time.Hour))), time.Second},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.answer)
			clk := newSleepClock()
			// The ceiling allows one wait, so the second answer is the error.
			c := newClient(t, s.URL, WithClock(clk), WithRateLimitCeiling(tt.wait))

			_, err := c.Read(t.Context(), Request{Method: "GET", Path: "/x"})
			if err == nil {
				t.Fatal("no error")
			}

			var limit *RateLimitError
			if errors.As(err, &limit) && !limit.RetryAt.Equal(clk.Now().Add(tt.wait)) {
				t.Errorf("RetryAt = %v, want %v after the local time %v", limit.RetryAt, tt.wait, clk.Now())
			}

			if got := clk.slept(); !slices.Equal(got, []time.Duration{tt.wait}) {
				t.Errorf("slept %v, want one wait of %v", got, tt.wait)
			}
		})
	}
}

func TestNamedTimeWithoutADateCountsFromTheLocalClock(t *testing.T) {
	limited := answer(429, "", "Retry-After", testStart().Add(30*time.Second).Format(http.TimeFormat))
	brokenDate := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Date", "today")
		limited(w, r)
	}

	for name, first := range map[string]http.HandlerFunc{"none": dated(time.Time{}, limited), "broken": brokenDate} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, first, answer(200, `{}`))
			clk := newSleepClock()

			_, err := newClient(t, s.URL, WithClock(clk)).Read(t.Context(), Request{Method: "GET", Path: "/x"})
			if got := clk.slept(); err != nil || !slices.Equal(got, []time.Duration{30 * time.Second}) {
				t.Errorf("err = %v, slept %v", err, got)
			}
		})
	}
}

func TestRateLimitErrorFields(t *testing.T) {
	s := newServer(t, answer(429, `{"message":"slow down"}`,
		"X-RateLimit-Limit", "5000", "X-RateLimit-Remaining", "42", "Retry-After", "120"))

	_, err := newClient(t, s.URL, WithClock(newSleepClock())).Read(t.Context(), Request{Method: "GET", Path: "/x"})

	var limit *RateLimitError
	if !errors.As(err, &limit) {
		t.Fatalf("err = %v", err)
	}

	if limit.Limit != 5000 || limit.Remaining != 42 || !limit.Authenticated || limit.Status.Message != "slow down" {
		t.Errorf("limit = %+v", limit)
	}
}

func TestRateLimitWaits(t *testing.T) {
	const second = time.Second

	after := func(secs string) http.HandlerFunc { return answer(429, "", "Retry-After", secs) }
	unnamed := answer(429, "")
	ok := answer(200, `{}`)
	reset := strconv.FormatInt(testStart().Add(-time.Hour).Unix(), 10)
	pastReset := dated(testStart(), answer(403, "", "X-RateLimit-Remaining", "0", "X-RateLimit-Reset", reset))

	tests := map[string]struct {
		ceiling time.Duration
		answers []http.HandlerFunc
		sleeps  []time.Duration
		// back is the time from the last answer to RetryAt, 0 for a call that succeeds.
		back time.Duration
	}{
		"no time named":                {time.Minute, []http.HandlerFunc{unnamed}, []time.Duration{time.Minute}, 2 * time.Minute},
		"no time named, doubled":       {3 * time.Minute, []http.HandlerFunc{unnamed, unnamed, ok}, []time.Duration{time.Minute, 2 * time.Minute}, 0},
		"a 502, then no time named":    {time.Minute, []http.HandlerFunc{answer(502, ""), unnamed, ok}, []time.Duration{second / 2, time.Minute}, 0},
		"a past reset, then no time":   {3 * time.Minute, []http.HandlerFunc{pastReset, unnamed, ok}, []time.Duration{second, 2 * time.Minute}, 0},
		"no wait named":                {time.Minute, []http.HandlerFunc{after("0"), ok}, []time.Duration{0}, 0},
		"a 503 with no wait named":     {time.Minute, []http.HandlerFunc{answer(503, "", "Retry-After", "0"), ok}, []time.Duration{0}, 0},
		"together at the ceiling":      {time.Minute, []http.HandlerFunc{after("20"), after("40"), ok}, []time.Duration{20 * second, 40 * second}, 0},
		"together past the ceiling":    {time.Minute, []http.HandlerFunc{after("20"), after("41")}, []time.Duration{20 * second}, 41 * second},
		"a 503 counts to the ceiling":  {time.Minute, []http.HandlerFunc{answer(503, "", "Retry-After", "20"), after("41")}, []time.Duration{20 * second}, 41 * second},
		"a first wait past it":         {time.Minute, []http.HandlerFunc{after("61")}, nil, 61 * second},
		"out of attempts":              {time.Minute, []http.HandlerFunc{after("5")}, []time.Duration{5 * second, 5 * second}, 5 * second},
		"waiting turned off":           {0, []http.HandlerFunc{after("1")}, nil, second},
		"waiting turned off, negative": {-1, []http.HandlerFunc{after("1")}, nil, second},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, tt.answers...)
			clk := newSleepClock()
			c := newClient(t, s.URL, WithClock(clk), WithRateLimitCeiling(tt.ceiling))

			_, err := c.Read(t.Context(), Request{Method: "GET", Path: "/x"})

			var limit *RateLimitError
			if errors.As(err, &limit) != (tt.back > 0) || tt.back == 0 && err != nil {
				t.Fatalf("err = %v", err)
			}

			if limit != nil && !limit.RetryAt.Equal(clk.Now().Add(tt.back)) {
				t.Errorf("RetryAt = %v, want %v after the answer", limit.RetryAt, tt.back)
			}

			if got := clk.slept(); !slices.Equal(got, tt.sleeps) {
				t.Errorf("slept %v, want %v", got, tt.sleeps)
			}

			if got := len(s.received()); got != len(tt.sleeps)+1 {
				t.Errorf("server got %d requests, want %d", got, len(tt.sleeps)+1)
			}
		})
	}
}

func TestARetryAfterOfAFailureAndTheCeiling(t *testing.T) {
	const backoff = 500 * time.Millisecond

	for name, tt := range map[string]struct {
		ceiling time.Duration
		status  int
		reads   bool
		sleeps  []time.Duration
	}{
		"a read of a 503, waiting off":            {0, 503, true, []time.Duration{backoff}},
		"a read of a 408, waiting off":            {0, 408, true, []time.Duration{backoff}},
		"a read of a 503, a negative ceiling":     {-1, 503, true, []time.Duration{backoff}},
		"a write of a 503, waiting off":           {0, 503, false, nil},
		"a read of a 503 past a positive ceiling": {1, 503, true, nil},
	} {
		t.Run(name, func(t *testing.T) {
			s := newServer(t, answer(tt.status, "", "Retry-After", "1"), answer(200, `{}`))
			clk := newSleepClock()
			c := newClient(t, s.URL, WithClock(clk), WithRateLimitCeiling(tt.ceiling))

			call := c.Write
			if tt.reads {
				call = c.Read
			}

			_, err := call(t.Context(), Request{Method: "GET", Path: "/x"})

			var status *StatusError
			if tt.sleeps != nil && err != nil || tt.sleeps == nil && (!errors.As(err, &status) || status.StatusCode != tt.status) {
				t.Errorf("err = %v", err)
			}

			if got := clk.slept(); !slices.Equal(got, tt.sleeps) {
				t.Errorf("slept %v, want %v", got, tt.sleeps)
			}

			if got := len(s.received()); got != len(tt.sleeps)+1 {
				t.Errorf("server got %d requests, want %d", got, len(tt.sleeps)+1)
			}
		})
	}
}

func TestZeroWaitWithWaitingOff(t *testing.T) {
	s := newServer(t, answer(429, "", "Retry-After", "0"))

	_, err := newClient(t, s.URL, WithRateLimitCeiling(0)).Read(t.Context(), Request{Method: "GET", Path: "/x"})

	var limit *RateLimitError
	if !errors.As(err, &limit) || len(s.received()) != 1 {
		t.Errorf("err = %v after %d requests", err, len(s.received()))
	}
}

func TestWaitPastTheDeadline(t *testing.T) {
	s := newServer(t, answer(429, "", "Retry-After", "50"))
	clk := newSleepClock()

	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()

	_, err := newClient(t, s.URL, WithClock(clk)).Write(ctx, Request{Method: "POST", Path: "/x"})

	var limit *RateLimitError
	if !errors.As(err, &limit) || !limit.RetryAt.Equal(testStart().Add(50*time.Second)) {
		t.Errorf("err = %v", err)
	}

	if len(clk.slept()) != 0 || len(s.received()) != 1 {
		t.Errorf("slept %v, sent %d requests", clk.slept(), len(s.received()))
	}
}

func TestConcurrentCallsDoNotShareTheWaits(t *testing.T) {
	const calls = 8

	var (
		mu   sync.Mutex
		seen = map[string]int{}
	)

	// Every call is limited once, for a wait that two calls together would take past the ceiling.
	s := newServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path]++
		first := seen[r.URL.Path] == 1
		mu.Unlock()

		if first {
			answer(429, "", "Retry-After", "50")(w, r)
		} else {
			answer(200, `{}`)(w, r)
		}
	})

	// A sleep moves the clock for every call, so the timeout is longer than all of them.
	c := newClient(t, s.URL, WithClock(newSleepClock()), WithTimeout(time.Hour))

	var wg sync.WaitGroup
	for i := range calls {
		wg.Go(func() {
			if _, err := c.Write(t.Context(), Request{Method: "POST", Path: fmt.Sprintf("/%d", i)}); err != nil {
				t.Errorf("call %d: %v", i, err)
			}
		})
	}

	wg.Wait()

	if got := len(s.received()); got != 2*calls {
		t.Errorf("server got %d requests, want %d", got, 2*calls)
	}
}
