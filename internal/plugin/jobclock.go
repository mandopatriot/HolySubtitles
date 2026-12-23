package plugin

import (
	"context"
	"sync"
	"time"
)

// jobClock is a job's context: it ends when its parent does, or with
// context.DeadlineExceeded once the job has run for its time limit. The time
// an upload waits for a server that is away doesn't count (holdClock).
type jobClock struct {
	context.Context // the parent, for its values
	done            chan struct{}

	mu    sync.Mutex
	err   error
	timer *time.Timer
	left  time.Duration // when the clock last started or stopped
	since time.Time     // when it last started
	holds int
}

type clockKey struct{}

// withJobClock starts a job's clock. The caller must call stop.
func withJobClock(parent context.Context, limit time.Duration) (ctx context.Context, stop func()) {
	c := &jobClock{Context: parent, done: make(chan struct{}), left: limit}
	c.mu.Lock()
	c.startLocked()
	c.mu.Unlock()
	unwatch := context.AfterFunc(parent, func() { c.end(parent.Err()) })
	return c, func() {
		unwatch()
		c.end(context.Canceled)
	}
}

func (c *jobClock) Done() <-chan struct{} { return c.done }

func (c *jobClock) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *jobClock) Value(key any) any {
	if key == (clockKey{}) {
		return c
	}
	return c.Context.Value(key)
}

func (c *jobClock) startLocked() {
	c.since = time.Now()
	c.timer = time.AfterFunc(c.left, func() { c.end(context.DeadlineExceeded) })
}

func (c *jobClock) end(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err == nil {
		c.err = err
		c.timer.Stop()
		close(c.done)
	}
}

// holdClock stops the clock of ctx's job, if it has one, until resume is
// called. A job's uploads can hold it at the same time.
func holdClock(ctx context.Context) (resume func()) {
	c, _ := ctx.Value(clockKey{}).(*jobClock)
	if c == nil {
		return func() {}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.holds++; c.holds == 1 && c.err == nil {
		c.timer.Stop()
		c.left -= time.Since(c.since)
	}
	return sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.holds--; c.holds == 0 && c.err == nil {
			c.startLocked()
		}
	})
}
