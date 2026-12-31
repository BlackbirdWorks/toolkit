package main_test

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

// childEnv makes the test binary run as the command of TestTerminal instead of the tests.
const childEnv = "TOOLKIT_TEST_CHILD"

// What that command does.
const (
	// reads one line and succeeds
	reads = "reads"
	// reports every interrupt until it reads a line. It fails then: it can end before toolkit has seen the
	// keyboard's signal, so a success would not tell whether toolkit was interrupted
	counting = "counting"
	// reports every interrupt, ignores the terminate signal and never ends
	deaf = "deaf"
)

func TestMain(m *testing.M) {
	if mode := os.Getenv(childEnv); mode != "" {
		os.Exit(runChild(mode, os.Args[1]))
	}
	os.Exit(m.Run())
}

// runChild is not a shell script: a shell runs a trap only between commands, so bash loses sight of a signal
// that arrives just before its read blocks until something is typed. Here the signals are caught before
// "ready" is printed and each one is reported at once.
func runChild(mode, group string) int {
	signals := make(chan os.Signal, 8)
	if mode != reads {
		signal.Notify(signals, os.Interrupt)
	}
	if mode == deaf {
		signal.Ignore(syscall.SIGTERM)
	}
	if err := os.WriteFile(group, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		fmt.Println(err)
		return 1
	}
	lines := make(chan string)
	go func() {
		for scanner := bufio.NewScanner(os.Stdin); scanner.Scan(); {
			lines <- scanner.Text()
		}
	}()
	fmt.Println("ready")
	for {
		select {
		case <-signals:
			fmt.Println("got INT")
		case line := <-lines:
			if mode == deaf {
				continue
			}
			fmt.Println("got:" + line)
			if mode == counting {
				return 3
			}
			return 0
		}
	}
}

// TestTerminal runs the built binary on a pseudo terminal: the command reads it, and what is typed there
// reaches the command once.
func TestTerminal(t *testing.T) {
	t.Parallel()

	const (
		ctrlC = "\x03"
		soft  = "soft"
		again = "retry"
	)
	wraps := map[string][]string{
		soft:  {"step", "soft", "--stop-timeout", "1h", "--"},
		again: {"retry", "--attempts", "1", "--"},
	}
	type step struct {
		typed  string
		signal os.Signal
		want   string
	}
	tests := []struct {
		name    string
		mode    string
		steps   []step
		wantErr bool
	}{
		{
			name: "reads a line", mode: reads,
			steps: []step{{typed: "hello\n", want: "got:hello"}},
		},
		{
			name: "interrupt from the keyboard", mode: counting, wantErr: true,
			steps: []step{{typed: ctrlC, want: "got INT"}, {typed: "hello\n", want: "got:hello"}},
		},
		{
			name: "terminate from elsewhere is passed on as an interrupt", mode: counting, wantErr: true,
			steps: []step{{signal: syscall.SIGTERM, want: "got INT"}, {typed: "hello\n", want: "got:hello"}},
		},
		{
			// the first signal comes from elsewhere: the command's answer shows that toolkit has taken it, so
			// the one from the keyboard cannot merge with it
			name: "interrupt from the keyboard as the second signal ends it", mode: deaf, wantErr: true,
			steps: []step{{signal: syscall.SIGTERM, want: "got INT"}, {typed: ctrlC}},
		},
	}
	tool := buildTool(t)
	self, err := os.Executable()
	require.NoError(t, err)
	for _, tc := range tests {
		for wrap, args := range wraps {
			t.Run(wrap+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				group := filepath.Join(t.TempDir(), "group")
				killGroupOf(t, group)
				master, slave := testhelpers.OpenPTY(t)
				require.NoError(t, master.SetDeadline(time.Now().Add(readLimit)))
				argv := append(append([]string{}, args...), self, group)
				cmd := exec.Command(tool, argv...)
				cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
				// GORACE: a race build otherwise waits a second before it exits
				cmd.Env = []string{"PATH=" + os.Getenv("PATH"), childEnv + "=" + tc.mode, "GORACE=atexit_sleep_ms=0"}
				// a session of its own with the pseudo terminal as its controlling terminal
				cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true}
				require.NoError(t, cmd.Start())
				t.Cleanup(func() { _ = cmd.Process.Kill() })
				require.NoError(t, slave.Close())

				screen := bufio.NewReader(master)
				got := readScreen(t, screen, "ready")
				for _, s := range tc.steps {
					if s.signal != nil {
						require.NoError(t, cmd.Process.Signal(s.signal))
					} else {
						_, err := master.WriteString(s.typed)
						require.NoError(t, err)
					}
					if s.want != "" {
						got += readScreen(t, screen, s.want)
					}
				}
				// the terminal reports an error once nothing holds it: every process is gone
				for {
					line, err := screen.ReadString('\n')
					got += line
					if err != nil {
						require.NotErrorIs(t, err, os.ErrDeadlineExceeded, "screen: %s", got)
						break
					}
				}
				err := cmd.Wait()
				if tc.wantErr {
					require.Error(t, err, "screen: %s", got)
				} else {
					require.NoError(t, err)
				}
				if tc.mode == counting {
					assert.Equal(t, 1, strings.Count(got, "got INT"), "screen: %s", got)
				}
			})
		}
	}
}

// readScreen reads lines until one ends with want: a terminal echoes what is typed on the same line.
func readScreen(t *testing.T, r *bufio.Reader, want string) string {
	t.Helper()
	var all string
	for {
		line, err := r.ReadString('\n')
		all += line
		require.NoError(t, err, "screen so far: %s", all)
		if strings.HasSuffix(strings.TrimRight(line, "\r\n"), want) {
			return all
		}
	}
}
