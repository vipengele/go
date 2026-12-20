// Package clocktest provides an agent.Clock that a test moves itself, so that a Store's Claims and
// delivery leases expire without real time passing.
//
// The clock NewManual returns stands still until the test calls Advance. A test that drives code
// sleeping in another goroutine waits for that sleep to register, by polling Pending, before it
// advances.
package clocktest

import (
	"context"
	"sync"
	"time"
)

// Manual is an agent.Clock whose time moves only through Advance. Its methods are safe to call
// from any goroutine.
type Manual struct {
	mu       sync.Mutex
	now      time.Time
	sleepers []*sleeper
}

// sleeper is a pending Sleep, woken by closing wake once the clock reaches at.
type sleeper struct {
	at   time.Time
	wake chan struct{}
}

// NewManual returns a Manual clock reading start.
func NewManual(start time.Time) *Manual {
	return &Manual{now: start}
}

// Now returns the time on the clock.
func (m *Manual) Now() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.now
}

// Sleep blocks until an Advance reaches now+d or ctx ends. It returns ctx.Err() when ctx ends
// first, including when ctx has already ended, and nil when Advance wakes it. A d of zero or less
// returns nil at once.
func (m *Manual) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d <= 0 {
		return nil
	}

	m.mu.Lock()
	s := &sleeper{at: m.now.Add(d), wake: make(chan struct{})}
	m.sleepers = append(m.sleepers, s)
	m.mu.Unlock()

	select {
	case <-s.wake:
		return nil
	case <-ctx.Done():
		m.mu.Lock()
		defer m.mu.Unlock()
		for i, x := range m.sleepers {
			if x == s {
				m.sleepers = append(m.sleepers[:i], m.sleepers[i+1:]...)
				return ctx.Err()
			}
		}
		// Advance woke s while ctx ended; the clock reached the deadline, so the sleep elapsed.
		return nil
	}
}

// Advance moves the clock forward by d and wakes every Sleep whose deadline the new time reaches.
// It panics when d is negative, since the clock never moves backwards.
func (m *Manual) Advance(d time.Duration) {
	if d < 0 {
		panic("clocktest: Advance with a negative duration")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.now = m.now.Add(d)
	waiting := m.sleepers[:0]
	for _, s := range m.sleepers {
		if s.at.After(m.now) {
			waiting = append(waiting, s)
			continue
		}
		close(s.wake)
	}
	clear(m.sleepers[len(waiting):])
	m.sleepers = waiting
}

// Pending returns the number of sleeps waiting on the clock. A sleep that has been woken, or whose
// context has ended, is not counted.
func (m *Manual) Pending() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sleepers)
}
