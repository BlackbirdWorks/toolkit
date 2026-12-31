// Package proc starts child processes under one rule. Each child gets its own process group. When the
// context is cancelled the group is interrupted; if it is still there after a bounded wait it is
// terminated and then killed. A second signal to this process (see NotifyContext) ends the wait at once.
//
// A child whose stdin is a terminal stays in this process's group, so that it can read the terminal. The
// terminal's signals then reach it directly and are not sent again; any other cancellation signals the
// child alone, not what it started.
//
// A process cannot tell a terminal's SIGINT, SIGHUP or SIGQUIT from the same signal sent to it alone. In a
// shared group such a signal is therefore never sent on: the child gets the terminate after the wait, or at
// once by a second signal or a SIGTERM.
package proc

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

const (
	// DefaultStopTimeout is the wait after the interrupt when a command sets none.
	DefaultStopTimeout = 90 * time.Second
	// termGrace is the wait after the terminate signal before the group is killed.
	termGrace = time.Second
)

type forceKey struct{}

// signalled is the cause of a context cancelled by a signal to this process.
type signalled struct{ sig os.Signal }

func (s signalled) Error() string { return "signal: " + s.sig.String() }

// fromTerminal reports whether ctx was cancelled by a signal that a terminal sends to its whole group.
func fromTerminal(ctx context.Context) bool {
	var s signalled
	if !errors.As(context.Cause(ctx), &s) {
		return false
	}
	return s.sig == os.Interrupt || s.sig == syscall.SIGQUIT || s.sig == syscall.SIGHUP
}

// SurviveBrokenPipe keeps the process alive when stdout or stderr is a pipe that nobody reads: the write
// returns an error instead of SIGPIPE killing the process, so that the command can clean up, report the
// failure and exit. The signal is caught, not ignored: commands that toolkit starts keep the default.
// Windows never sends it.
func SurviveBrokenPipe() {
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
}

// NotifyContext returns a context cancelled by the first signal on signals. A second signal stops every
// running child at once. After the second one, restore is called, so that a third signal can end the
// process. The returned stop releases the watcher.
func NotifyContext(
	parent context.Context, signals <-chan os.Signal, restore func(),
) (context.Context, context.CancelFunc) {
	force, forceCancel := context.WithCancelCause(context.Background())
	ctx, cancel := context.WithCancelCause(context.WithValue(parent, forceKey{}, force))
	done := make(chan struct{})
	go func() {
		for _, act := range []context.CancelCauseFunc{cancel, forceCancel} {
			select {
			case sig := <-signals:
				act(signalled{sig})
			case <-done:
				return
			}
		}
		restore()
	}()
	var once sync.Once
	return ctx, func() {
		once.Do(func() { close(done) })
		cancel(nil)
	}
}

// CleanupContext returns a bounded context detached from parent's cancellation so teardown still
// runs after a first signal. If parent came from NotifyContext, a second signal cancels it at once.
func CleanupContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), timeout)
	force, ok := parent.Value(forceKey{}).(context.Context)
	if !ok {
		return ctx, cancel
	}
	stop := context.AfterFunc(force, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// Cmd is an exec.Cmd that follows the rule of this package. Start it with Run, Output, CombinedOutput, or Start and Wait.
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
	// shared is true when the child is in this process's group (its stdin is a terminal).
	shared  bool
	stop    time.Duration
	done    chan struct{}
	watcher sync.WaitGroup
}

// Command is exec.CommandContext under the rule of this package.
func Command(ctx context.Context, name string, args ...string) *Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	ownGroup(cmd)
	return &Cmd{Cmd: cmd, ctx: ctx}
}

// Start launches the command in its process group and starts the cancellation escalation watcher.
// Call Wait to finish the command and release its watcher.
func (c *Cmd) Start() error {
	stop := c.StopTimeout
	if stop <= 0 {
		stop = DefaultStopTimeout
	}
	c.stop = stop
	if isTerminal(c.Stdin) {
		c.shared = true
		shareGroup(c.ctx, c.Cmd)
	}
	// exec's own kill of the direct child must come after ours of the group
	c.WaitDelay = stop + 2*termGrace
	if err := c.Cmd.Start(); err != nil {
		return err
	}
	adopt(c.Cmd)
	c.done = make(chan struct{})
	c.watcher.Add(1)
	go func() {
		defer c.watcher.Done()
		c.escalate(c.done, c.stop)
	}()
	return nil
}

// Wait waits for a command started with Start to exit, stops the escalation watcher, and reaps its group.
func (c *Cmd) Wait() error {
	defer release(c.Cmd)
	err := c.Cmd.Wait()
	close(c.done)
	c.watcher.Wait()
	// a shared group is this process's own: it is never killed as a whole
	if !c.shared && (c.Reap || c.ctx.Err() != nil) {
		kill(c.Cmd)
	}
	if errors.Is(err, exec.ErrWaitDelay) && c.ProcessState.Success() {
		err = nil
	}
	// Wait returns nil for a cancellation that came while only the output was still pending
	if err == nil {
		return c.ctx.Err()
	}
	return err
}

// Run starts the command and waits for it and for its output. A command that exits successfully while
// something it left behind still holds its output is a success, unless the context is cancelled before
// Run is done: then the error is the context's.
func (c *Cmd) Run() error {
	if err := c.Start(); err != nil {
		return err
	}
	return c.Wait()
}

// escalate follows the interrupt (sent by exec through Cancel) until the command is done.
func (c *Cmd) escalate(done <-chan struct{}, stop time.Duration) {
	select {
	case <-done:
		return
	case <-c.ctx.Done():
	}
	force, ok := c.ctx.Value(forceKey{}).(context.Context)
	if !ok {
		force = context.Background()
	}
	select {
	case <-done:
		return
	case <-force.Done():
		if !c.Relay {
			c.kill()
			return
		}
		// a child in this group got the terminal's signal itself: give it the grace to act on it
		if c.shared && fromTerminal(force) {
			select {
			case <-done:
				return
			case <-time.After(termGrace):
			}
		}
	case <-time.After(stop):
	}
	c.terminate()
	select {
	case <-done:
	case <-time.After(termGrace):
		c.kill()
	}
}

func (c *Cmd) terminate() {
	if c.shared {
		_ = c.Process.Signal(syscall.SIGTERM)
		return
	}
	terminate(c.Cmd)
}

func (c *Cmd) kill() {
	if c.shared {
		_ = c.Process.Kill()
		return
	}
	kill(c.Cmd)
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
