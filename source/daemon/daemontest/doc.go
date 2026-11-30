// Package daemontest is a kit for tests of code built on [go.vipengele.org/daemon], written
// against that package's exported API only (ADR-0028).
//
// [NewRunner] returns a scripted [daemon.Runner] whose Start can fail, hang until its context
// ends, or succeed, whose Stop can return an error or ignore its context, and which records the
// calls it receives. [Start] runs a [daemon.Supervisor] serving on 127.0.0.1:0, returns once every
// Runner has started or once Run has returned, and stops it when the test ends. A Runner whose
// Start hangs keeps Start from returning until the start timeout expires, so a test of that
// timeout drives the Supervisor itself.
//
// A test of code served over HTTP starts a daemon with a handler:
//
//	d := daemontest.Start(t, daemontest.Config{Handler: h})
//	resp, err := http.Get(d.URL() + "/")
//	if err != nil {
//		t.Fatal(err)
//	}
//	defer resp.Body.Close()
//	d.Stop()
//
// A test of a start timeout hangs a Runner's Start and advances a fake clock past the timeout.
// The clock is a clocktest.Manual, from go.vipengele.org/commons/clock/clocktest; the test waits
// for the Supervisor to arm its timer before it advances, by polling Pending:
//
//	clock := clocktest.New(time.Unix(0, 0))
//	r := daemontest.NewRunner(t, "slow", daemontest.HangStart())
//	s, err := daemon.New([]daemon.Runner{r},
//		daemon.WithClock(clock), daemon.WithStartTimeout(time.Minute))
//	if err != nil {
//		t.Fatal(err)
//	}
//	done := make(chan error, 1)
//	go func() { done <- s.Run(ctx) }()
//	for clock.Pending() < 1 {
//		time.Sleep(time.Millisecond)
//	}
//	clock.Advance(time.Minute)
//	if err := <-done; !errors.Is(err, daemon.ErrStartTimeout) {
//		t.Fatalf("Run = %v, want ErrStartTimeout", err)
//	}
package daemontest
