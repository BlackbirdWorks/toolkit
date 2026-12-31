//go:build unix

package main_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

// readLimit bounds every read: a test that would wait for ever fails instead.
const readLimit = 30 * time.Second

func buildTool(t *testing.T) string {
	t.Helper()
	tool := filepath.Join(t.TempDir(), "toolkit")
	out, err := exec.Command("go", "build", "-o", tool, ".").CombinedOutput()
	require.NoError(t, err, string(out))
	return tool
}

// killGroupOf stops what a failed test left behind: the group whose id the script wrote to file.
func killGroupOf(t *testing.T, file string) {
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		raw, err := os.ReadFile(file)
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 1 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})
}

// TestSignals sends real signals to the built binary: the workload of `pgo check` and what it started
// must be gone afterwards. --stop-timeout is an hour, so only the signals themselves can end a wait.
func TestSignals(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	tests := []struct {
		name    string
		wrap    []string
		onInt   string
		signals []os.Signal
		want    string
	}{
		{
			name: "second signal kills the workload", onInt: "echo got INT",
			signals: []os.Signal{syscall.SIGINT, syscall.SIGTERM}, want: "got INT",
		},
		{
			name: "step soft passes the cancellation on", wrap: []string{"step", "soft", "--stop-timeout", "1h", "--"},
			onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGTERM}, want: "got INT",
		},
		{
			name: "second signal to step soft", wrap: []string{"step", "soft", "--stop-timeout", "1h", "--"},
			onInt: "echo got INT", signals: []os.Signal{syscall.SIGINT, syscall.SIGTERM}, want: "got INT",
		},
		{
			name: "hangup", onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGHUP}, want: "got INT",
		},
		{
			name: "quit", onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGQUIT}, want: "got INT",
		},
		{
			name: "hangup of step soft", wrap: []string{"step", "soft", "--stop-timeout", "1h", "--"},
			onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGHUP}, want: "got INT",
		},
		{
			name: "quit of retry", wrap: []string{"retry", "--attempts", "1", "--"},
			onInt: "echo got INT; exit 0", signals: []os.Signal{syscall.SIGQUIT}, want: "got INT",
		},
		{
			name: "quit twice", onInt: "echo got INT",
			signals: []os.Signal{syscall.SIGQUIT, syscall.SIGHUP}, want: "got INT",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			group := filepath.Join(dir, "group")
			killGroupOf(t, group)
			rustc := testhelpers.WriteExec(t, filepath.Join(dir, "rustc"), "#!/bin/sh\necho 'host: h'\n")
			script := testhelpers.WriteExec(
				t,
				filepath.Join(dir, "work.sh"),
				"echo $$ > '"+group+"'\ntrap '' INT TERM; sleep 600 &\ntrap '"+tc.onInt+
					"' INT; trap - TERM\necho ready\nwhile :; do :; done\n",
			)
			workload := filepath.Join(dir, "w.yaml")
			require.NoError(t, os.WriteFile(workload, []byte("run: [bash, \""+script+"\"]\n"), 0o644))
			check := []string{
				"pgo", "check", "--binary", rustc, "--workload", workload, "--dir", dir, "--rustc", rustc,
				"--stop-timeout", "1h",
			}
			argv := check
			if tc.wrap != nil {
				argv = append(append(append([]string{}, tc.wrap...), tool), check...)
			}
			// every process holds the write end: the end of the file means they are all gone
			read, write, err := os.Pipe()
			require.NoError(t, err)
			defer read.Close()
			require.NoError(t, read.SetReadDeadline(time.Now().Add(readLimit)))
			cmd := exec.Command(tool, argv...)
			cmd.Stdout, cmd.Stderr = write, write
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			require.NoError(t, cmd.Start())
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			require.NoError(t, write.Close())

			lines := bufio.NewReader(read)
			got := readUntil(t, lines, "ready")
			require.NoError(t, cmd.Process.Signal(tc.signals[0]))
			got += readUntil(t, lines, tc.want)
			for _, sig := range tc.signals[1:] {
				require.NoError(t, cmd.Process.Signal(sig))
			}
			rest, err := io.ReadAll(lines)
			require.NoError(t, err)
			require.Error(t, cmd.Wait())
			assert.Contains(t, got+string(rest), tc.want)
		})
	}
}

// TestIgnoredHangup starts toolkit as nohup does: a hangup must not cancel anything.
func TestIgnoredHangup(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	tests := []struct {
		name string
		wrap []string
	}{
		{name: "step soft", wrap: []string{"step", "soft", "--"}},
		{name: "retry", wrap: []string{"retry", "--attempts", "1", "--"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gate := filepath.Join(t.TempDir(), "gate")
			require.NoError(t, syscall.Mkfifo(gate, 0o600))
			argv := append([]string{"-c", `trap '' HUP; exec "$@"`, "bash", tool}, tc.wrap...)
			argv = append(argv, "bash", "-c", `echo ready; read -r x < "$0"; echo done`, gate)
			read, write, err := os.Pipe()
			require.NoError(t, err)
			defer read.Close()
			require.NoError(t, read.SetReadDeadline(time.Now().Add(readLimit)))
			cmd := exec.Command("bash", argv...)
			cmd.Stdout, cmd.Stderr = write, write
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			require.NoError(t, cmd.Start())
			t.Cleanup(func() { _ = cmd.Process.Kill() })
			require.NoError(t, write.Close())
			// read and write, so that opening it does not wait for the reader
			open, err := os.OpenFile(gate, os.O_RDWR, 0)
			require.NoError(t, err)
			defer open.Close()

			lines := bufio.NewReader(read)
			readUntil(t, lines, "ready")
			require.NoError(t, cmd.Process.Signal(syscall.SIGHUP))
			_, err = open.WriteString("go\n")
			require.NoError(t, err)
			readUntil(t, lines, "done")
			require.NoError(t, cmd.Wait())
		})
	}
}

func TestPipedStdin(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	tests := []struct {
		name string
		wrap []string
	}{
		{name: "step soft", wrap: []string{"step", "soft", "--"}},
		{name: "retry", wrap: []string{"retry", "--attempts", "1", "--"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(tool, append(tc.wrap, "bash", "-c", `read -r x; echo "got:$x"`)...)
			cmd.Stdin = strings.NewReader("hello\n")
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			out, err := cmd.Output()
			require.NoError(t, err)
			assert.Equal(t, "got:hello\n", string(out))
		})
	}
}

func TestHelp(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	tests := []struct {
		name string
		argv []string
	}{
		{name: "step soft", argv: []string{"step", "soft", "--help"}},
		{name: "retry", argv: []string{"retry", "--help"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := exec.Command(tool, tc.argv...).CombinedOutput()
			require.NoError(t, err, string(out))
			text := strings.Join(strings.Fields(string(out)), " ")
			assert.Contains(t, text, "SIGKILL")
			assert.Contains(t, text, "ignore the interrupt")
			assert.Contains(t, text, "terminal")
		})
	}
}

// closedPipe returns the write end of a pipe that nobody reads, as stdout of `toolkit ... | true`.
func closedPipe(t *testing.T) *os.File {
	t.Helper()
	read, write, err := os.Pipe()
	require.NoError(t, err)
	require.NoError(t, read.Close())
	t.Cleanup(func() { _ = write.Close() })
	return write
}

// TestBrokenPipeOfCommand checks that a command which toolkit starts still dies from SIGPIPE.
func TestBrokenPipeOfCommand(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	cmd := exec.Command(tool, "retry", "--attempts", "1", "--", "bash", "-c", `kill -PIPE $$; echo survived`)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	out, err := cmd.Output()
	require.Error(t, err)
	assert.NotContains(t, string(out), "survived")
}

// renameBlocker runs blocked once the manifest is staged, at the last check before the first rename.
type renameBlocker struct {
	context.Context

	pattern string
	blocked func() error
}

func (c renameBlocker) Err() error {
	if found, err := filepath.Glob(c.pattern); err != nil || len(found) == 0 {
		return err
	}
	return c.blocked()
}

// failRenameEnv names the destination whose rename TestMain's child process makes fail.
const failRenameEnv = "TOOLKIT_TEST_FAIL_RENAME"

// TestMain also serves as a toolkit whose rename of one destination fails, which the built binary cannot
// be made to do. It is set up as main is, and writes to its own stdout and stderr.
func TestMain(m *testing.M) {
	blocked, ok := os.LookupEnv(failRenameEnv)
	if !ok {
		os.Exit(m.Run())
	}
	proc.SurviveBrokenPipe()
	var once sync.Once
	ctx := renameBlocker{
		Context: context.Background(),
		pattern: filepath.Join(filepath.Dir(blocked), ".SOURCE.json.tmp-*"),
		blocked: func() (err error) {
			// a folder that is not empty cannot be renamed over
			once.Do(func() {
				err = errors.Join(os.Remove(blocked), os.MkdirAll(filepath.Join(blocked, "keep"), 0o750))
			})
			return err
		},
	}
	os.Exit(cli.Main(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, os.LookupEnv, cli.BuildInfo{}))
}

// TestGoldenCopyClosedStdout runs `golden copy | true`: the report cannot be written, and stderr and the
// exit code must still tell what happened to the files.
func TestGoldenCopyClosedStdout(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	src := t.TempDir()
	names := []string{"a", "b", "c"}
	for _, name := range names {
		require.NoError(t, os.WriteFile(filepath.Join(src, name), []byte("new "+name+"\n"), 0o600))
	}
	for _, args := range [][]string{
		{"init", "-q"},
		{"add", "."},
		{"-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false",
			"commit", "-q", "-m", "init"},
	} {
		out, err := exec.Command("git", append([]string{"-C", src}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}

	tests := []struct {
		name  string
		extra []string
		// blocked is the file whose rename fails.
		blocked string
		stderr  string
		updated []string
	}{
		{
			name: "text", stderr: "toolkit: files were replaced, but write report: ", updated: names,
		},
		{
			name: "json", extra: []string{"--json"},
			stderr: "toolkit: files were replaced, but write report: ", updated: names,
		},
		{
			name: "failed rename", blocked: "b", updated: []string{"a"},
			stderr: "toolkit: 1 golden copy check(s) failed: 1 of 3 files replaced, manifest not updated\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dst := t.TempDir()
			require.NoError(t, os.Mkdir(filepath.Join(dst, "out"), 0o750))
			for _, name := range append([]string{"SOURCE.json"}, names...) {
				require.NoError(t, os.WriteFile(filepath.Join(dst, "out", name), []byte("old\n"), 0o600))
			}
			cfg := filepath.Join(dst, "copy.yaml")
			require.NoError(t, os.WriteFile(cfg, []byte("repository: example/source\ntargetDir: out\n"+
				"manifest: out/SOURCE.json\nfiles:\n  - from: a\n  - from: b\n  - from: c\n"), 0o600))

			argv := append([]string{"golden", "copy", "--config", cfg, "--source", src, "--root", dst}, tc.extra...)
			cmd := exec.Command(tool, argv...)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
			if tc.blocked != "" {
				cmd = exec.Command(os.Args[0], argv...)
				cmd.Env = []string{
					"PATH=" + os.Getenv("PATH"), failRenameEnv + "=" + filepath.Join(dst, "out", tc.blocked),
				}
			}
			var stderr strings.Builder
			cmd.Stdout, cmd.Stderr = closedPipe(t), &stderr
			var exit *exec.ExitError
			require.ErrorAs(t, cmd.Run(), &exit)
			assert.Equal(t, 1, exit.ExitCode(), "%s", exit)
			assert.Contains(t, stderr.String(), tc.stderr)

			for _, name := range names {
				if name == tc.blocked {
					assert.DirExists(t, filepath.Join(dst, "out", name))
					continue
				}
				want := "old\n"
				if slices.Contains(tc.updated, name) {
					want = "new " + name + "\n"
				}
				got, err := os.ReadFile(filepath.Join(dst, "out", name))
				require.NoError(t, err)
				assert.Equal(t, want, string(got))
			}
			manifest, err := os.ReadFile(filepath.Join(dst, "out", "SOURCE.json"))
			require.NoError(t, err)
			assert.Equal(t, tc.blocked == "", strings.Contains(string(manifest), "example/source"))
			staged, err := filepath.Glob(filepath.Join(dst, "out", ".*.tmp-*"))
			require.NoError(t, err)
			assert.Empty(t, staged)
		})
	}
}

// TestGoldenRunClosedStdout runs `golden drift | true` and `golden refresh | true`: the placed copy and
// the work folder must be gone although the first result line cannot be written.
func TestGoldenRunClosedStdout(t *testing.T) {
	t.Parallel()

	tool := buildTool(t)
	tests := []struct {
		name    string
		sub     string
		fixture string
		stderr  string
	}{
		{name: "drift", sub: "drift", fixture: "old\n", stderr: "toolkit: write result: "},
		{
			name: "refresh", sub: "refresh", fixture: "new\n",
			stderr: "toolkit: fixtures written before the run stopped: 1: write result: ",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root, temp := t.TempDir(), t.TempDir()
			for name, content := range map[string]string{
				"golden.yaml": "manifest: manifest.yaml\ncommands:\n  - name: rows\n" +
					"    copy: [{from: input, to: placed/rows}]\n" +
					"    steps: [{run: [cp, placed/rows/rows, \"{out}/rows\"]}]\n" +
					"    outputs: [{path: data/rows}]\n",
				"input/rows": "new\n",
				"data/rows":  "old\n",
			} {
				require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(content), 0o600))
			}

			cmd := exec.Command(tool, "golden", tc.sub, "--config", filepath.Join(root, "golden.yaml"), "--root", root)
			cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + temp}
			var stderr strings.Builder
			cmd.Stdout, cmd.Stderr = closedPipe(t), &stderr
			var exit *exec.ExitError
			require.ErrorAs(t, cmd.Run(), &exit)

			assert.Equal(t, 1, exit.ExitCode(), "%s", exit)
			assert.Contains(t, stderr.String(), tc.stderr)
			assert.NoDirExists(t, filepath.Join(root, "placed", "rows"))
			left, err := os.ReadDir(temp)
			require.NoError(t, err)
			assert.Empty(t, left, "the work folder is left behind")
			got, err := os.ReadFile(filepath.Join(root, "data", "rows"))
			require.NoError(t, err)
			assert.Equal(t, tc.fixture, string(got))
		})
	}
}

func readUntil(t *testing.T, r *bufio.Reader, want string) string {
	t.Helper()
	var all string
	for {
		line, err := r.ReadString('\n')
		require.NoError(t, err, "output so far: %s", all)
		all += line
		if line == want+"\n" {
			return all
		}
	}
}
