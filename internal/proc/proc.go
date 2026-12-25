// Package proc starts child processes under one rule. Each child gets its own process group. When the
// context is cancelled the group is interrupted; if it is still there after a bounded wait it is
// terminated and then killed. A second signal to this process (see NotifyContext) ends the wait at once.
package proc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

const (
	// DefaultStopTimeout is the wait after the interrupt when a command sets none.
	DefaultStopTimeout = 90 * time.Second
	// termGrace is the wait after the terminate signal before the group is killed.
	termGrace = time.Second
)

type forceKey struct{}

// NotifyContext returns a context cancelled by the first signal on signals. A second signal stops every
// running child at once. After the second one, restore is called, so that a third signal can end the
// process. The returned stop releases the watcher.
func NotifyContext(
	parent context.Context, signals <-chan os.Signal, restore func(),
) (context.Context, context.CancelFunc) {
	force, forceCancel := context.WithCancel(context.Background())
	ctx, cancel := context.WithCancel(context.WithValue(parent, forceKey{}, force))
	done := make(chan struct{})
	go func() {
		for _, act := range []context.CancelFunc{cancel, forceCancel} {
			select {
			case <-signals:
				act()
			case <-done:
				return
			}
		}
		restore()
	}()
	var once sync.Once
	return ctx, func() {
		once.Do(func() { close(done) })
		cancel()
	}
}

// Cmd is an exec.Cmd that follows the rule of this package. Start it with Run, Output or CombinedOutput.
type Cmd struct {
	*exec.Cmd

	// StopTimeout is the wait after the interrupt (DefaultStopTimeout when not positive).
	StopTimeout time.Duration
	// Relay is for a command that runs other commands, such as toolkit itself: a second signal
	// terminates it first, so that it can stop its own children, and kills it only after a grace period.
	Relay bool
	// Reap kills what a finished command left running in its group, also without a cancellation.
	Reap bool

	ctx context.Context
}

// Command is exec.CommandContext under the rule of this package.
func Command(ctx context.Context, name string, args ...string) *Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	ownGroup(cmd)
	return &Cmd{Cmd: cmd, ctx: ctx}
}

// Run starts the command and waits for it and for its output. A command that exits successfully while
// something it left behind still holds its output is a success.
func (c *Cmd) Run() error {
	stop := c.StopTimeout
	if stop <= 0 {
		stop = DefaultStopTimeout
	}
	// exec's own kill of the direct child must come after ours of the group
	c.WaitDelay = stop + 2*termGrace
	if err := c.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	var watcher sync.WaitGroup
	watcher.Add(1)
	go func() {
		defer watcher.Done()
		c.escalate(done, stop)
	}()
	err := c.Wait()
	close(done)
	watcher.Wait()
	if c.Reap || c.ctx.Err() != nil {
		kill(c.Cmd)
	}
	if errors.Is(err, exec.ErrWaitDelay) && c.ProcessState.Success() {
		return nil
	}
	return err
}

// escalate follows the interrupt (sent by exec through Cancel) until the command is done.
func (c *Cmd) escalate(done <-chan struct{}, stop time.Duration) {
	select {
	case <-done:
		return
	case <-c.ctx.Done():
	}
	var force <-chan struct{}
	if f, ok := c.ctx.Value(forceKey{}).(context.Context); ok {
		force = f.Done()
	}
	select {
	case <-done:
		return
	case <-force:
		if !c.Relay {
			kill(c.Cmd)
			return
		}
	case <-time.After(stop):
	}
	terminate(c.Cmd)
	select {
	case <-done:
	case <-time.After(termGrace):
		kill(c.Cmd)
	}
}

// Output runs the command and returns its stdout.
func (c *Cmd) Output() ([]byte, error) {
	var out bytes.Buffer
	c.Stdout = &out
	err := c.Run()
	return out.Bytes(), err
}

// CombinedOutput runs the command and returns stdout and stderr together.
func (c *Cmd) CombinedOutput() ([]byte, error) {
	var out bytes.Buffer
	w := io.Writer(&out)
	c.Stdout = w
	c.Stderr = w
	err := c.Run()
	return out.Bytes(), err
}
