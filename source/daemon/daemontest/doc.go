// Package daemontest is a kit for tests of a daemon built on [go.vipengele.org/host] with the
// companions of [go.vipengele.org/daemon], written against their exported API only (ADR-0086).
//
// [NewService] returns a scripted [host.Service] whose Start can fail, hang until its context
// ends, or succeed, whose Stop can return an error or ignore its context, and which records the
// calls it receives. [Start] runs a [host.Secondary] Host serving on 127.0.0.1:0, returns once every
// member has started or once Run has returned, and stops it when the test ends. A Service whose
// Start hangs keeps Start from returning until the start timeout expires, so a test of that
// timeout drives the Host itself.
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
// A test of a daemon with companions adds them to the Host in Configure:
//
//	d := daemontest.Start(t, daemontest.Config{
//		Services: []host.Service{worker},
//		Configure: func(h *host.Host) {
//			daemon.UseInstanceLock(h, id, opts)
//			daemon.UseUpdateGuard(h, machine)
//		},
//	})
//
// A test of a start timeout hangs a Service's Start and advances a fake clock past the timeout.
// The clock is a clocktest.Manual, from go.vipengele.org/commons/clock/clocktest; the test waits
// for the Host to arm its timer before it advances, by polling Pending:
//
//	clock := clocktest.New(time.Unix(0, 0))
//	h, err := host.New(host.Secondary(),
//		host.WithClock(clock), host.WithStartTimeout(time.Minute))
//	if err != nil {
//		t.Fatal(err)
//	}
//	h.Add(daemontest.NewService(t, "slow", daemontest.HangStart()))
//	done := make(chan error, 1)
//	go func() { done <- h.Run(ctx) }()
//	for clock.Pending() < 1 {
//		time.Sleep(time.Millisecond)
//	}
//	clock.Advance(time.Minute)
//	if err := <-done; !errors.Is(err, host.ErrStartTimeout) {
//		t.Fatalf("Run = %v, want ErrStartTimeout", err)
//	}
package daemontest
