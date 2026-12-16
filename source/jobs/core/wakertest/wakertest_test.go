package wakertest_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"go.vipengele.org/commons/clock/clocktest"
	"go.vipengele.org/jobs/core"
	"go.vipengele.org/jobs/core/wakertest"
)

// delivery is one request the test server received and the clock reading when it arrived.
type delivery struct {
	body        string
	contentType string
	at          time.Time
}

// recorder is a test server that records each delivery and answers with status, or runs onPost
// when it is set.
type recorder struct {
	clk *clocktest.Manual

	mu         sync.Mutex
	deliveries []delivery
	status     int
	onPost     func(body string)
}

func newRecorder(t *testing.T, clk *clocktest.Manual) (*recorder, *httptest.Server) {
	t.Helper()
	rec := &recorder{clk: clk, status: http.StatusOK}
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.deliveries = append(rec.deliveries, delivery{
			body: string(b), contentType: r.Header.Get("Content-Type"), at: clk.Now(),
		})
		status, onPost := rec.status, rec.onPost
		rec.mu.Unlock()
		if onPost != nil {
			onPost(string(b))
		}
		rw.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return rec, srv
}

func (r *recorder) setStatus(s int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.status = s
}

func (r *recorder) got() []delivery {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]delivery(nil), r.deliveries...)
}

// start is the time every test's manual clock begins at.
func start() time.Time { return time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC) }

func setup(t *testing.T, opts ...wakertest.Option) (*clocktest.Manual, *wakertest.Waker, *recorder, *httptest.Server) {
	t.Helper()
	clk := clocktest.New(start())
	rec, srv := newRecorder(t, clk)
	return clk, wakertest.New(clk, append([]wakertest.Option{wakertest.WithHTTPClient(srv.Client())}, opts...)...), rec, srv
}

func register(t *testing.T, w *wakertest.Waker, target, body string, at time.Time) core.Handle {
	t.Helper()
	h, err := w.Register(t.Context(), core.Wakeup{Target: target, Body: json.RawMessage(body), At: at})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	return h
}

func TestDelivery(t *testing.T) {
	clk, w, rec, srv := setup(t)
	register(t, w, srv.URL, `{"n":2}`, start().Add(2*time.Second))
	register(t, w, srv.URL, `{"n":1}`, start().Add(time.Second))

	w.Advance(500 * time.Millisecond)
	if got := rec.got(); len(got) != 0 {
		t.Fatalf("delivered before due: %v", got)
	}

	w.Advance(5 * time.Second)
	got := rec.got()
	if len(got) != 2 {
		t.Fatalf("deliveries = %d, want 2", len(got))
	}
	for i, want := range []struct {
		body string
		at   time.Time
	}{{`{"n":1}`, start().Add(time.Second)}, {`{"n":2}`, start().Add(2 * time.Second)}} {
		if got[i].body != want.body || !got[i].at.Equal(want.at) {
			t.Errorf("delivery %d = %s at %s, want %s at %s", i, got[i].body, got[i].at, want.body, want.at)
		}
		if got[i].contentType != "application/json" {
			t.Errorf("delivery %d Content-Type = %q", i, got[i].contentType)
		}
	}
	if !clk.Now().Equal(start().Add(5500 * time.Millisecond)) {
		t.Errorf("clock = %s, want start+5.5s", clk.Now())
	}
	if p := w.Pending(); len(p) != 0 {
		t.Errorf("Pending = %v, want none", p)
	}
}

func TestRedelivery(t *testing.T) {
	_, w, rec, srv := setup(t, wakertest.WithRedeliveryBackoff(time.Second, 3*time.Second))
	rec.setStatus(http.StatusInternalServerError)
	h := register(t, w, srv.URL, `{}`, start())

	// Failures at 0s, 1s, 3s and 6s: backoffs of 1s, 2s and then the 3s cap.
	w.Advance(6 * time.Second)
	got := rec.got()
	wantAt := []time.Duration{0, time.Second, 3 * time.Second, 6 * time.Second}
	if len(got) != len(wantAt) {
		t.Fatalf("deliveries = %d, want %d", len(got), len(wantAt))
	}
	for i, d := range wantAt {
		if !got[i].at.Equal(start().Add(d)) {
			t.Errorf("delivery %d at %s, want start+%s", i, got[i].at, d)
		}
	}

	rec.setStatus(http.StatusNoContent)
	w.Advance(2 * time.Second)
	if n := len(rec.got()); n != len(wantAt) {
		t.Fatalf("redelivered before the backoff elapsed: %d deliveries", n)
	}
	w.Advance(time.Second)
	if n := len(rec.got()); n != len(wantAt)+1 {
		t.Fatalf("deliveries = %d, want %d", n, len(wantAt)+1)
	}
	w.Advance(time.Hour)
	if n := len(rec.got()); n != len(wantAt)+1 {
		t.Errorf("redelivered after success: %d deliveries", n)
	}

	regs := w.Registrations()
	if len(regs) != 1 || regs[0].Handle != h || !regs[0].Delivered || regs[0].Attempts != 5 {
		t.Errorf("Registrations = %+v, want one delivered after 5 attempts", regs)
	}
}

func TestRedeliveryOn3xx(t *testing.T) {
	_, w, rec, srv := setup(t)
	rec.setStatus(http.StatusMultipleChoices)
	register(t, w, srv.URL, `{}`, start())

	w.Advance(0)
	rec.setStatus(http.StatusIMUsed)
	w.Advance(wakertest.DefaultInitialBackoff)
	if p := w.Pending(); len(p) != 0 || len(rec.got()) != 2 {
		t.Errorf("Pending = %+v after %d deliveries, want a 300 redelivered and a 226 settled", p, len(rec.got()))
	}
}

// TestRedeliveryBackoffNearTheDurationRange checks that a maximum past half the range of
// time.Duration is not doubled into an overflow: the first failure waits the initial backoff and
// the second waits exactly the maximum, with no delivery in between.
func TestRedeliveryBackoffNearTheDurationRange(t *testing.T) {
	const initial = time.Duration(1<<62 + 1)
	const maxBackoff = time.Duration(math.MaxInt64)
	_, w, rec, srv := setup(t, wakertest.WithRedeliveryBackoff(initial, maxBackoff))
	rec.setStatus(http.StatusInternalServerError)
	register(t, w, srv.URL, `{}`, start())

	w.Advance(initial - 1)
	if n := len(rec.got()); n != 1 {
		t.Fatalf("deliveries = %d before the initial backoff elapsed, want 1", n)
	}
	w.Advance(1)
	got := rec.got()
	if len(got) != 2 || !got[1].at.Equal(start().Add(initial)) {
		t.Fatalf("deliveries = %v, want a second at start+%s", got, initial)
	}

	w.Advance(maxBackoff - 1)
	if n := len(rec.got()); n != 2 {
		t.Fatalf("deliveries = %d inside the maximum backoff, want 2", n)
	}
	w.Advance(1)
	got = rec.got()
	if want := start().Add(initial).Add(maxBackoff); len(got) != 3 || !got[2].at.Equal(want) {
		t.Fatalf("deliveries = %v, want a third at %s", got, want)
	}
}

// TestRedeliveryBackoffBoundary checks the backoff where a doubling lands exactly on the maximum,
// one nanosecond short of it, where the initial backoff is already past half of it, and where the
// maximum is so large that doubling it would overflow.
func TestRedeliveryBackoffBoundary(t *testing.T) {
	const s = time.Second
	for _, tc := range []struct {
		name         string
		initial, max time.Duration
		wantWaits    []time.Duration
	}{
		{"double lands on the maximum", s, 2 * s, []time.Duration{s, 2 * s, 2 * s}},
		{"initial is exactly half the maximum rounded down", s, 2*s + 1, []time.Duration{s, 2 * s, 2*s + 1}},
		{"initial is past half the maximum", s + 1, 2*s + 1, []time.Duration{s + 1, 2*s + 1, 2*s + 1}},
		{"maximum is the largest duration", s, math.MaxInt64, []time.Duration{s, 2 * s, 4 * s}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, w, rec, srv := setup(t, wakertest.WithRedeliveryBackoff(tc.initial, tc.max))
			rec.setStatus(http.StatusInternalServerError)
			register(t, w, srv.URL, `{}`, start())

			w.Advance(0)
			at := start()
			for i, wait := range tc.wantWaits {
				w.Advance(wait - 1)
				if n := len(rec.got()); n != i+1 {
					t.Fatalf("deliveries = %d before backoff %d of %s elapsed, want %d", n, i, wait, i+1)
				}
				w.Advance(1)
				at = at.Add(wait)
				got := rec.got()
				if len(got) != i+2 || !got[i+1].at.Equal(at) {
					t.Fatalf("deliveries = %v, want delivery %d at %s", got, i+1, at)
				}
			}
		})
	}
}

func TestRedeliveryTransportError(t *testing.T) {
	_, w, rec, srv := setup(t)
	register(t, w, "http://127.0.0.1:1/unreachable", `{}`, start())
	register(t, w, srv.URL, `{}`, start().Add(time.Second))

	w.Advance(time.Second)
	if n := len(rec.got()); n != 1 {
		t.Errorf("reachable deliveries = %d, want 1", n)
	}
	p := w.Pending()
	if len(p) != 1 || p[0].Attempts != 2 {
		t.Errorf("Pending = %+v, want the unreachable one after 2 attempts", p)
	}
}

func TestCancel(t *testing.T) {
	_, w, rec, srv := setup(t)
	h := register(t, w, srv.URL, `{}`, start().Add(time.Second))
	for range 2 {
		if err := w.Cancel(t.Context(), h); err != nil {
			t.Fatalf("Cancel: %v", err)
		}
	}
	if err := w.Cancel(t.Context(), "unknown"); err != nil {
		t.Errorf("Cancel of an unknown handle: %v", err)
	}

	w.Advance(time.Minute)
	if got := rec.got(); len(got) != 0 {
		t.Errorf("cancelled Wake-up delivered: %v", got)
	}
	regs := w.Registrations()
	if len(regs) != 1 || !regs[0].Cancelled || regs[0].Delivered {
		t.Errorf("Registrations = %+v, want one cancelled", regs)
	}

	delivered := register(t, w, srv.URL, `{}`, start())
	w.Advance(0)
	if err := w.Cancel(t.Context(), delivered); err != nil {
		t.Errorf("Cancel of a delivered Wake-up: %v", err)
	}
	if r := w.Registrations()[1]; !r.Delivered || r.Cancelled {
		t.Errorf("delivered Registration = %+v, want delivered and not cancelled", r)
	}
}

func TestHorizon(t *testing.T) {
	_, w, _, srv := setup(t)
	if w.MaxAhead() != 0 {
		t.Fatalf("MaxAhead = %s, want 0", w.MaxAhead())
	}
	register(t, w, srv.URL, `{}`, start().Add(1000*time.Hour))

	w.SetMaxAhead(time.Hour)
	if w.MaxAhead() != time.Hour {
		t.Fatalf("MaxAhead = %s, want 1h", w.MaxAhead())
	}
	register(t, w, srv.URL, `{}`, start().Add(time.Hour))
	h, err := w.Register(t.Context(), core.Wakeup{Target: srv.URL, At: start().Add(time.Hour + time.Nanosecond)})
	if !errors.Is(err, core.ErrInvalid) || h != "" {
		t.Errorf("Register beyond the horizon = %q, %v; want no handle and ErrInvalid", h, err)
	}
	if n := len(w.Registrations()); n != 2 {
		t.Errorf("Registrations = %d, want 2", n)
	}
}

func TestLose(t *testing.T) {
	_, w, rec, srv := setup(t)
	h := register(t, w, srv.URL, `{}`, start().Add(time.Second))
	w.Lose(h)

	w.Advance(time.Minute)
	if got := rec.got(); len(got) != 0 {
		t.Errorf("lost Wake-up delivered: %v", got)
	}
	if err := w.Cancel(t.Context(), h); err != nil {
		t.Errorf("Cancel of a lost Wake-up: %v", err)
	}
	regs := w.Registrations()
	if len(regs) != 1 || !regs[0].Lost || regs[0].Cancelled {
		t.Errorf("Registrations = %+v, want one lost", regs)
	}
	if p := w.Pending(); len(p) != 0 {
		t.Errorf("Pending = %v, want none", p)
	}
}

func TestQuiescence(t *testing.T) {
	clk, w, rec, srv := setup(t)
	rec.mu.Lock()
	rec.onPost = func(body string) {
		if body == `{"step":1}` {
			register(t, w, srv.URL, `{"step":2}`, clk.Now())
		}
	}
	rec.mu.Unlock()
	register(t, w, srv.URL, `{"step":1}`, start().Add(time.Second))

	w.Advance(time.Second)
	got := rec.got()
	if len(got) != 2 || got[1].body != `{"step":2}` {
		t.Fatalf("deliveries = %v, want step 1 then step 2", got)
	}
	if p := w.Pending(); len(p) != 0 {
		t.Errorf("Pending = %v, want none", p)
	}
}

func TestFailRegister(t *testing.T) {
	_, w, _, srv := setup(t)
	boom := errors.New("boom")
	w.FailRegister(boom)
	for range 2 {
		if h, err := w.Register(t.Context(), core.Wakeup{Target: srv.URL, At: start()}); !errors.Is(err, boom) || h != "" {
			t.Fatalf("Register = %q, %v; want no handle and boom", h, err)
		}
	}
	if n := len(w.Registrations()); n != 0 {
		t.Fatalf("Registrations = %d after failed Registers, want 0", n)
	}
	w.FailRegister(nil)
	register(t, w, srv.URL, `{}`, start())
}

func TestBookkeeping(t *testing.T) {
	_, w, _, srv := setup(t)
	delivered := register(t, w, srv.URL, `{"a":1}`, start())
	cancelled := register(t, w, srv.URL, `{}`, start().Add(time.Hour))
	lost := register(t, w, srv.URL, `{}`, start().Add(time.Hour))
	pending := register(t, w, srv.URL, `{}`, start().Add(time.Hour))
	if err := w.Cancel(t.Context(), cancelled); err != nil {
		t.Fatal(err)
	}
	w.Lose(lost)
	w.Advance(time.Minute)

	regs := w.Registrations()
	want := []core.Handle{delivered, cancelled, lost, pending}
	if len(regs) != len(want) {
		t.Fatalf("Registrations = %d, want %d", len(regs), len(want))
	}
	seen := map[core.Handle]bool{}
	for i, h := range want {
		if regs[i].Handle != h {
			t.Errorf("Registrations[%d] = %s, want %s", i, regs[i].Handle, h)
		}
		seen[h] = true
	}
	if len(seen) != len(want) {
		t.Errorf("handles are not unique: %v", want)
	}
	if string(regs[0].Wakeup.Body) != `{"a":1}` || !regs[0].Delivered || regs[0].Attempts != 1 {
		t.Errorf("delivered Registration = %+v", regs[0])
	}

	regs[0].Wakeup.Body[0] = 'x'
	if string(w.Registrations()[0].Wakeup.Body) != `{"a":1}` {
		t.Error("Registrations aliases the Waker's Body")
	}

	p := w.Pending()
	if len(p) != 1 || p[0].Handle != pending {
		t.Errorf("Pending = %+v, want only %s", p, pending)
	}
}

func TestConcurrentRegister(t *testing.T) {
	_, w, _, srv := setup(t)
	const n = 50
	handles := make([]core.Handle, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			h, err := w.Register(context.Background(), core.Wakeup{Target: srv.URL, At: start()})
			if err != nil {
				t.Error(err)
			}
			handles[i] = h
		})
	}
	wg.Go(func() { w.Advance(0) })
	wg.Wait()
	w.Advance(0)

	seen := map[core.Handle]bool{}
	for _, h := range handles {
		seen[h] = true
	}
	if len(seen) != n {
		t.Errorf("unique handles = %d, want %d", len(seen), n)
	}
	if regs := w.Registrations(); len(regs) != n {
		t.Errorf("Registrations = %d, want %d", len(regs), n)
	}
	if p := w.Pending(); len(p) != 0 {
		t.Errorf("Pending = %d, want 0", len(p))
	}
}

func TestWithRedeliveryBackoffRejectsUnusableValues(t *testing.T) {
	for _, tc := range []struct {
		name         string
		initial, max time.Duration
	}{
		{"zero both", 0, 0},
		{"zero max", time.Second, 0},
		{"max below initial", 2 * time.Second, time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("WithRedeliveryBackoff(%v, %v) did not panic", tc.initial, tc.max)
				}
			}()
			wakertest.WithRedeliveryBackoff(tc.initial, tc.max)
		})
	}
}

func TestWithRedeliveryBackoffAcceptsUsableValues(t *testing.T) {
	for _, tc := range []struct {
		name         string
		initial, max time.Duration
	}{
		{"max equals initial", time.Second, time.Second},
		{"max above initial", time.Second, time.Minute},
		{"smallest initial", time.Nanosecond, time.Nanosecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wakertest.WithRedeliveryBackoff(tc.initial, tc.max)
		})
	}
}
