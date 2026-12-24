package host

import (
	"context"
	"errors"
	"testing"
)

func TestNewServiceRunsUntilStopped(t *testing.T) {
	s := NewService("s", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, WithOrder(7))
	if s.Name() != "s" || orderOf(s) != 7 || completes(s) || isCompanion(s) {
		t.Errorf("name %q, order %d, completes %v, companion %v", s.Name(), orderOf(s), completes(s), isCompanion(s))
	}
	if err := s.Start(t.Context()); err != nil {
		t.Fatalf("Start = %v", err)
	}
	if err := s.Start(t.Context()); !errors.Is(err, errStarted) {
		t.Errorf("second Start = %v, want %v", err, errStarted)
	}
	if err := s.Err(); err != nil {
		t.Errorf("Err while running = %v, want nil", err)
	}
	if err := s.Stop(t.Context()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	<-s.Done()
	if err := s.Err(); !errors.Is(err, context.Canceled) {
		t.Errorf("Err = %v, want %v", err, context.Canceled)
	}
}

func TestNewTaskCompletes(t *testing.T) {
	task := NewTask("t", func(context.Context) error { return nil }, WithOrder(3))
	if !task.Completes() || orderOf(task) != 3 {
		t.Errorf("completes %v, order %d", task.Completes(), orderOf(task))
	}
	if err := task.Start(t.Context()); err != nil {
		t.Fatalf("Start = %v", err)
	}
	<-task.Done()
	if err := task.Err(); err != nil {
		t.Errorf("Err = %v, want nil", err)
	}
}

func TestNewServiceWithANilFunctionExitsWithErrNilFunc(t *testing.T) {
	s := NewService("s", nil)
	if err := s.Start(t.Context()); err != nil {
		t.Fatalf("Start = %v", err)
	}
	<-s.Done()
	if err := s.Err(); !errors.Is(err, ErrNilFunc) {
		t.Errorf("Err = %v, want %v", err, ErrNilFunc)
	}
}

func TestNewServiceStoppedBeforeItStartsRunsNothing(t *testing.T) {
	s := NewService("s", func(context.Context) error { t.Error("run was called"); return nil })
	if err := s.Stop(t.Context()); err != nil {
		t.Errorf("Stop = %v, want nil", err)
	}
	if err := s.Start(t.Context()); !errors.Is(err, context.Canceled) {
		t.Errorf("Start = %v, want it to wrap %v", err, context.Canceled)
	}
}

func TestStopOfAServiceThatRunsOnReturnsTheEndOfItsContext(t *testing.T) {
	release := make(chan struct{})
	s := NewService("s", func(context.Context) error { <-release; return nil })
	if err := s.Start(t.Context()); err != nil {
		t.Fatalf("Start = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Stop(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Stop = %v, want %v", err, context.Canceled)
	}
	close(release)
	<-s.Done()
}
