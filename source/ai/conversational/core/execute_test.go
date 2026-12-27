package conversational

import (
	"context"
	"encoding/json"
	"errors"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"weak"

	"go.vipengele.org/ai/core"
)

type sleepIn struct {
	N int `json:"n,omitempty"`
}

func toolSet(t *testing.T, tools ...Tool) ToolSet {
	t.Helper()
	s, err := NewToolSet(tools...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func handler[In any](t *testing.T, name string, fn func(context.Context, In) (Result, error)) Tool {
	t.Helper()
	tool, err := NewTool(name, "", fn)
	if err != nil {
		t.Fatal(err)
	}
	return tool
}

func callOf(id, name, input string) ai.ToolUse {
	return ai.ToolUse{ID: id, Name: name, Input: json.RawMessage(input)}
}

func resultText(t *testing.T, c ai.Content) (ai.ToolResult, string) {
	t.Helper()
	r, ok := c.(ai.ToolResult)
	if !ok || len(r.Content) != 1 {
		t.Fatalf("content %#v is not a one-block tool result", c)
	}
	return r, r.Content[0].(ai.Text).Text
}

func TestExecuteOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = 50
		s := toolSet(t, handler(t, "sleep", func(_ context.Context, in sleepIn) (Result, error) {
			time.Sleep(time.Duration(n-in.N) * time.Millisecond)
			return Result{Content: []ai.Content{ai.Text{Text: strconv.Itoa(in.N)}}}, nil
		}))
		msg := ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{ai.Text{Text: "running"}}}
		for i := range n {
			msg.Content = append(msg.Content, callOf("id"+strconv.Itoa(i), "sleep", `{"n":`+strconv.Itoa(i)+`}`))
		}
		got, err := s.Execute(t.Context(), msg)
		if err != nil {
			t.Fatal(err)
		}
		if got.Role != ai.RoleUser || len(got.Content) != n {
			t.Fatalf("Execute() = %s with %d blocks", got.Role, len(got.Content))
		}
		for i, c := range got.Content {
			r, text := resultText(t, c)
			if r.ToolUseID != "id"+strconv.Itoa(i) || text != strconv.Itoa(i) || r.IsError {
				t.Fatalf("result %d = %+v", i, r)
			}
		}
		req := Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: []ai.Content{ai.Text{}}}, msg, got}}
		if err := req.Validate(); err != nil {
			t.Fatalf("Validate() = %v", err)
		}
	})
}

func TestExecuteCapsConcurrency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = maxConcurrentTools * 3
		var running, peak atomic.Int64
		s := toolSet(t, handler(t, "count", func(_ context.Context, in sleepIn) (Result, error) {
			now := running.Add(1)
			for p := peak.Load(); now > p && !peak.CompareAndSwap(p, now); p = peak.Load() {
			}
			time.Sleep(time.Millisecond)
			running.Add(-1)
			return Result{Content: []ai.Content{ai.Text{Text: strconv.Itoa(in.N)}}}, nil
		}))
		msg := ai.Message{Role: ai.RoleAssistant}
		for i := range n {
			msg.Content = append(msg.Content, callOf("id"+strconv.Itoa(i), "count", `{"n":`+strconv.Itoa(i)+`}`))
		}
		got, err := s.Execute(t.Context(), msg)
		if err != nil {
			t.Fatal(err)
		}
		if p := peak.Load(); p > maxConcurrentTools || p == 0 {
			t.Fatalf("peak concurrent handlers = %d, want 1..%d", p, maxConcurrentTools)
		}
		for i, c := range got.Content {
			r, text := resultText(t, c)
			if r.ToolUseID != "id"+strconv.Itoa(i) || text != strconv.Itoa(i) || r.IsError {
				t.Fatalf("result %d = %+v", i, r)
			}
		}
	})
}

func TestExecuteCancelledWhileQueued(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var started atomic.Int64
		s := toolSet(t, handler(t, "blocks", func(ctx context.Context, _ sleepIn) (Result, error) {
			started.Add(1)
			<-ctx.Done()
			return Result{}, ctx.Err()
		}))
		msg := ai.Message{Role: ai.RoleAssistant}
		for i := range maxConcurrentTools * 2 {
			msg.Content = append(msg.Content, callOf(strconv.Itoa(i), "blocks", `{}`))
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		got, err := s.Execute(ctx, msg)
		if !errors.Is(err, context.DeadlineExceeded) || got.Content != nil {
			t.Fatalf("Execute() = %+v, %v; want no message and the context's error", got, err)
		}
		// Every worker has ended once the bubble is idle; one still blocked fails it as a deadlock.
		synctest.Wait()
		if n := started.Load(); n != maxConcurrentTools {
			t.Fatalf("%d handlers started, want %d", n, maxConcurrentTools)
		}
	})
}

func TestExecuteStartsNothingAfterCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var started atomic.Int64
		s := toolSet(t, handler(t, "ignores", func(context.Context, sleepIn) (Result, error) {
			started.Add(1)
			time.Sleep(time.Hour)
			return Result{}, nil
		}))
		msg := ai.Message{Role: ai.RoleAssistant}
		for i := range maxConcurrentTools * 3 {
			msg.Content = append(msg.Content, callOf(strconv.Itoa(i), "ignores", `{}`))
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := s.Execute(ctx, msg); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Execute() = %v, want context.DeadlineExceeded", err)
		}
		// The handlers that ignore ctx end after Execute returned; their workers then take no further use.
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		if n := started.Load(); n != maxConcurrentTools {
			t.Fatalf("%d handlers started, want %d", n, maxConcurrentTools)
		}
	})
}

func TestExecutePanicsLoseNoUse(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const n = maxConcurrentTools * 3
		s := toolSet(t, handler(t, "sometimes", func(_ context.Context, in sleepIn) (Result, error) {
			switch in.N % 3 {
			case 0:
				panic("boom")
			case 1:
				runtime.Goexit()
			}
			return Result{Content: []ai.Content{ai.Text{Text: strconv.Itoa(in.N)}}}, nil
		}))
		msg := ai.Message{Role: ai.RoleAssistant}
		for i := range n {
			msg.Content = append(msg.Content, callOf("id"+strconv.Itoa(i), "sometimes", `{"n":`+strconv.Itoa(i)+`}`))
		}
		got, err := s.Execute(t.Context(), msg)
		if err != nil {
			t.Fatal(err)
		}
		if got.Role != ai.RoleUser || len(got.Content) != n {
			t.Fatalf("got role %v with %d results, want %v with %d", got.Role, len(got.Content), ai.RoleUser, n)
		}
		for i, c := range got.Content {
			r, text := resultText(t, c)
			want, isError := strconv.Itoa(i), false
			if i%3 != 2 {
				want, isError = "the tool panicked", true
			}
			if r.ToolUseID != "id"+strconv.Itoa(i) || text != want || r.IsError != isError {
				t.Fatalf("result %d = %+v, want %q", i, r, want)
			}
		}
		synctest.Wait()
	})
}

func TestExecuteErrorResults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := toolSet(t,
			handler(t, "panics", func(context.Context, sleepIn) (Result, error) { panic("secret-value") }),
			handler(t, "fails", func(context.Context, sleepIn) (Result, error) { return Result{}, errString("it failed") }),
			handler(t, "ok", func(context.Context, sleepIn) (Result, error) {
				return Result{Content: []ai.Content{ai.Text{Text: "fine"}}}, nil
			}),
		)
		msg := ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{
			callOf("1", "panics", `{}`), callOf("2", "missing", `{}`), callOf("3", "fails", `{}`),
			callOf("4", "ok", `{"n":"secret-value"}`), callOf("5", "ok", `{}`),
		}}
		got, err := s.Execute(t.Context(), msg)
		if err != nil {
			t.Fatal(err)
		}
		want := []struct {
			text    string
			isError bool
		}{
			{"the tool panicked", true},
			{"unknown tool", true},
			{"it failed", true},
			{`invalid input: field "n": expected int`, true},
			{"fine", false},
		}
		for i, w := range want {
			r, text := resultText(t, got.Content[i])
			if r.ToolUseID != strconv.Itoa(i+1) || text != w.text || r.IsError != w.isError {
				t.Errorf("result %d = %+v, want %q (IsError %v)", i, r, w.text, w.isError)
			}
		}
	})
}

func TestExecuteCancelled(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := toolSet(t,
			handler(t, "blocks", func(ctx context.Context, _ sleepIn) (Result, error) {
				<-ctx.Done()
				return Result{}, ctx.Err()
			}),
			handler(t, "ignores", func(context.Context, sleepIn) (Result, error) {
				time.Sleep(time.Hour)
				return Result{}, nil
			}),
		)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		msg := ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{callOf("1", "blocks", `{}`), callOf("2", "ignores", `{}`)}}
		got, err := s.Execute(ctx, msg)
		if !errors.Is(err, context.DeadlineExceeded) || got.Content != nil {
			t.Fatalf("Execute() = %+v, %v; want no message and the context's error", got, err)
		}
		// The handler that ignores its context answers after Execute returned. A goroutine still blocked once
		// it has, on its answer or anything else, fails the bubble as a deadlock.
		time.Sleep(time.Hour)
		synctest.Wait()
	})
}

// paddedInput returns an empty JSON object padded with whitespace to 4 KiB, a heap object of its own that a
// weak pointer can track, and that pointer.
func paddedInput() (json.RawMessage, weak.Pointer[byte]) {
	in := make(json.RawMessage, 4<<10)
	for i := range in {
		in[i] = ' '
	}
	in[0], in[len(in)-1] = '{', '}'
	return in, weak.Make(&in[0])
}

func TestExecuteReleasesOtherInputsOnCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := toolSet(t,
			handler(t, "ok", func(context.Context, sleepIn) (Result, error) { return Result{}, nil }),
			handler(t, "ignores", func(context.Context, sleepIn) (Result, error) {
				time.Sleep(time.Hour)
				return Result{}, nil
			}),
		)
		// The first tracked use answers before the cancellation; the second is still queued behind the
		// handlers that ignore their context, so it never starts.
		var finishedRef, queuedRef weak.Pointer[byte]
		build := func() ai.Message {
			var finished, queued json.RawMessage
			finished, finishedRef = paddedInput()
			queued, queuedRef = paddedInput()
			msg := ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{ai.ToolUse{ID: "finished", Name: "ok", Input: finished}}}
			for i := range maxConcurrentTools {
				msg.Content = append(msg.Content, callOf(strconv.Itoa(i), "ignores", `{}`))
			}
			msg.Content = append(msg.Content, ai.ToolUse{ID: "queued", Name: "ok", Input: queued})
			return msg
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, err := s.Execute(ctx, build()); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Execute() = %v, want context.DeadlineExceeded", err)
		}
		runtime.GC()
		if finishedRef.Value() != nil {
			t.Error("the input of a use that answered is reachable while other handlers run")
		}
		if queuedRef.Value() != nil {
			t.Error("the input of a use that never started is reachable while other handlers run")
		}
		time.Sleep(time.Hour)
		synctest.Wait()
	})
}

// lateCancel is a live context whose Err reports context.Canceled once cancelled is set, while Done stays
// open: a worker's send of its answer still succeeds, so only the collector's check of Err after the
// receive can refuse the answer.
type lateCancel struct {
	context.Context
	cancelled *atomic.Bool
}

func (c lateCancel) Err() error {
	if c.cancelled.Load() {
		return context.Canceled
	}
	return c.Context.Err()
}

func TestExecuteCancelledAtTheLastAnswer(t *testing.T) {
	var cancelled atomic.Bool
	ctx := lateCancel{Context: t.Context(), cancelled: &cancelled}
	// The handler runs after its worker has taken the only use, and cancels as it returns.
	s := toolSet(t, handler(t, "cancels", func(context.Context, sleepIn) (Result, error) {
		cancelled.Store(true)
		return Result{}, nil
	}))
	got, err := s.Execute(ctx, ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{callOf("1", "cancels", `{}`)}})
	if !errors.Is(err, context.Canceled) || got.Content != nil || got.Role != "" {
		t.Fatalf("Execute() = %+v, %v; want no message and context.Canceled", got, err)
	}
}

// cancelAfterFirstErr is a context that is live for the first call of Err and cancelled from the second on,
// which closes done. Execute's own check is the first call, so a worker taking a tool use makes the second.
type cancelAfterFirstErr struct {
	context.Context
	calls *atomic.Int32
	done  chan struct{}
}

func (c cancelAfterFirstErr) Done() <-chan struct{} { return c.done }

func (c cancelAfterFirstErr) Err() error {
	switch c.calls.Add(1) {
	case 1:
		return nil
	case 2:
		close(c.done)
	}
	return context.Canceled
}

func TestExecuteCancelledBeforeATakenUseStarts(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var started atomic.Bool
		s := toolSet(t, handler(t, "never", func(context.Context, sleepIn) (Result, error) {
			started.Store(true)
			return Result{}, nil
		}))
		ctx := cancelAfterFirstErr{Context: t.Context(), calls: new(atomic.Int32), done: make(chan struct{})}
		got, err := s.Execute(ctx, ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{callOf("1", "never", `{}`)}})
		if !errors.Is(err, context.Canceled) || got.Content != nil || got.Role != "" {
			t.Fatalf("Execute() = %+v, %v; want no message and context.Canceled", got, err)
		}
		synctest.Wait()
		if started.Load() {
			t.Fatal("a handler started after the context was done")
		}
	})
}

func TestExecuteReleasesLateResults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var lateRef weak.Pointer[byte]
		s := toolSet(t,
			handler(t, "late", func(context.Context, sleepIn) (Result, error) {
				time.Sleep(time.Hour)
				data := make([]byte, 4<<10)
				lateRef = weak.Make(&data[0])
				return Result{Content: []ai.Content{ai.Image{MediaType: "image/png", Data: data}}}, nil
			}),
			handler(t, "later", func(context.Context, sleepIn) (Result, error) {
				time.Sleep(3 * time.Hour)
				return Result{}, nil
			}),
		)
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		msg := ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{callOf("1", "late", `{}`), callOf("2", "later", `{}`)}}
		if _, err := s.Execute(ctx, msg); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Execute() = %v, want context.DeadlineExceeded", err)
		}
		// The late result exists once its handler has returned, while the other handler still runs.
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		runtime.GC()
		if lateRef.Value() != nil {
			t.Error("a result produced after Execute returned is reachable while other handlers run")
		}
		time.Sleep(2 * time.Hour)
		synctest.Wait()
	})
}

func TestExecuteDoneContext(t *testing.T) {
	ran := false
	s := toolSet(t, handler(t, "ok", func(context.Context, sleepIn) (Result, error) {
		ran = true
		return Result{}, nil
	}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Execute(ctx, ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{callOf("1", "ok", `{}`)}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Execute() = %v, want context.Canceled", err)
	}
	if ran {
		t.Fatal("a handler ran on a done context")
	}
}

func TestExecuteRejects(t *testing.T) {
	s := toolSet(t, handler(t, "ok", func(context.Context, sleepIn) (Result, error) { return Result{}, nil }))
	for name, msg := range map[string]ai.Message{
		"no tool use": {Role: ai.RoleAssistant, Content: []ai.Content{ai.Text{Text: "done"}}},
		"user role":   {Role: ai.RoleUser, Content: []ai.Content{callOf("1", "ok", `{}`)}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Execute(t.Context(), msg)
			var e *ai.Error
			if !errors.As(err, &e) || e.Kind != ai.InvalidRequest {
				t.Fatalf("Execute() = %v, want an InvalidRequest *Error", err)
			}
		})
	}
	if _, err := (ToolSet{}).Execute(t.Context(), ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{callOf("1", "ok", `{}`)}}); err != nil {
		t.Fatalf("zero ToolSet: Execute() = %v", err)
	}
}

func TestExecuteRejectsDuplicateIDs(t *testing.T) {
	var runs atomic.Int32
	s := toolSet(t, handler(t, "ok", func(context.Context, sleepIn) (Result, error) {
		runs.Add(1)
		return Result{}, nil
	}))
	msg := ai.Message{Role: ai.RoleAssistant, Content: []ai.Content{callOf("secret-id", "ok", `{}`), ai.Text{}, callOf("secret-id", "ok", `{}`)}}
	_, err := s.Execute(t.Context(), msg)
	var e *ai.Error
	if !errors.As(err, &e) || e.Kind != ai.InvalidRequest {
		t.Fatalf("Execute() = %v, want an InvalidRequest *Error", err)
	}
	if strings.Contains(err.Error(), "secret-id") {
		t.Fatalf("Execute() = %q, want an error without the tool use ID", err)
	}
	if n := runs.Load(); n != 0 {
		t.Fatalf("%d handlers ran, want none", n)
	}
}
