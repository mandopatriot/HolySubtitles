package plugin

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A context made from the job's ends with it and for the same reason, and
// the plugin stopping still reads as that, not as the time limit.
func TestJobClockEnds(t *testing.T) {
	ctx, stop := withJobClock(context.Background(), 30*time.Millisecond)
	defer stop()
	child, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	<-child.Done()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || !errors.Is(child.Err(), context.DeadlineExceeded) {
		t.Errorf("past the limit: %v, child %v", ctx.Err(), child.Err())
	}

	parent, quit := context.WithCancel(context.Background())
	ctx, stop = withJobClock(parent, time.Hour)
	defer stop()
	quit()
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Errorf("plugin stopping: %v", ctx.Err())
	}
}

// Two uploads waiting at once stop the clock once, and it starts again when
// the last of them carries on. A held job still ends with the plugin.
func TestHoldClock(t *testing.T) {
	const limit = 200 * time.Millisecond
	parent, quit := context.WithCancel(context.Background())
	defer quit()
	ctx, stop := withJobClock(parent, limit)
	defer stop()
	first, second := holdClock(ctx), holdClock(ctx)
	time.Sleep(limit)
	first()
	first() // counts once
	time.Sleep(limit)
	if ctx.Err() != nil {
		t.Fatalf("ended while held: %v", ctx.Err())
	}
	second()
	resumed := time.Now()
	<-ctx.Done()
	if d := time.Since(resumed); !errors.Is(ctx.Err(), context.DeadlineExceeded) || d < limit/2 {
		t.Errorf("%v %s after the wait, want the rest of its %s", ctx.Err(), d, limit)
	}

	ctx, stop = withJobClock(parent, limit)
	defer stop()
	defer holdClock(ctx)()
	quit()
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("a held job didn't end with the plugin")
	}
	holdClock(context.Background())() // no clock, nothing to hold
}
