package supervise

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestLoopWakeRunsBeforeEvery(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var rounds atomic.Int32
	wakes := make(chan chan struct{}, 4)
	first := make(chan struct{})
	wakes <- first
	wake := func() <-chan struct{} {
		select {
		case next := <-wakes:
			return next
		default:
			return make(chan struct{})
		}
	}
	ran := make(chan struct{}, 4)
	wait := func(ctx context.Context, d time.Duration) error {
		if d < time.Hour {
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}
	s := New(ctx, Options{Wait: wait})
	s.Start(Loop{Name: "advisor", Every: 2 * time.Hour, Wake: wake, Round: func(context.Context) error {
		rounds.Add(1)
		ran <- struct{}{}
		return nil
	}})
	<-ran
	select {
	case <-ran:
		t.Fatal("the loop ran again before it was woken")
	case <-time.After(50 * time.Millisecond):
	}
	close(first)
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("a wake did not start a round")
	}
	s.Stop("advisor")
	if rounds.Load() != 2 {
		t.Fatalf("rounds = %d", rounds.Load())
	}
}

// A round that calls Again runs the next one a second later instead of waiting out Every; a round that does not, or
// that fails, keeps its usual delay.
func TestLoopAgainRunsTheNextRoundWithinASecond(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waits := make(chan time.Duration, 8)
	wait := func(ctx context.Context, d time.Duration) error {
		waits <- d
		if len(waits) == cap(waits) {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}
	var rounds atomic.Int32
	s := New(ctx, Options{Wait: wait})
	s.Start(Loop{Name: "advisor", Every: time.Hour, RetryOnSchedule: true, Round: func(ctx context.Context) error {
		switch rounds.Add(1) {
		case 1:
			Again(ctx)
		case 2:
		case 3:
			Again(ctx)
			return errors.New("round failed")
		}
		return nil
	}})
	var got []time.Duration
	for range 3 {
		select {
		case d := <-waits:
			got = append(got, d)
		case <-time.After(5 * time.Second):
			t.Fatalf("the loop stopped waiting; waits %v", got)
		}
	}
	s.Stop("advisor")
	if got[0] > time.Second {
		t.Fatalf("delay after a round that called Again = %s, want a second at most", got[0])
	}
	if got[1] < 30*time.Minute {
		t.Fatalf("delay after a round that did not call Again = %s, want the rest of Every", got[1])
	}
	if got[2] < 30*time.Minute {
		t.Fatalf("delay after a failed round that called Again = %s, want its schedule", got[2])
	}
	// Again outside a supervised round is a no-op.
	Again(context.Background())
}
