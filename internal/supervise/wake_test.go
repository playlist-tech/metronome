package supervise

import (
	"context"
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
