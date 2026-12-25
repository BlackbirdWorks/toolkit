// Package step implements soft-failing command wrappers and warning/summary reporters.
package step

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

var firstErrLineRe = regexp.MustCompile(`^(error|::error::)`)

// Cmd groups step helper subcommands.
type Cmd struct {
	Soft   SoftCmd   `cmd:"" help:"Run a command, stream output, record failure/warning cause, and preserve exit code."`
	Report ReportCmd `cmd:"" help:"Emit warnings, summary lines, and failed output for soft-failing steps."`
}

// SoftCmd runs a command that is allowed to fail and writes cause= to GITHUB_OUTPUT.
type SoftCmd struct {
	Title   string   `default:"PGO" help:"Warning annotation title to capture from output." name:"title"`
	Log     string   `help:"Also write the command's stdout to this file (as with tee)." name:"log"`
	Command []string `arg:"" help:"Command and arguments to execute (use -- before flags)." passthrough:"partial"`
	// a toolkit command below has its own --stop-timeout for its own children
	StopTimeout time.Duration `default:"90s" help:"Wait after an interrupt before terminating the command." name:"stop-timeout"`
}

// Help is the detailed help of the command.
func (SoftCmd) Help() string {
	return "When stdin is a terminal the command stays in toolkit's process group, so that it can read the " +
		"terminal. SIGINT, SIGHUP and SIGQUIT are then taken to come from the terminal, which sends them to the " +
		"command as well, so toolkit does not send them again: sent to toolkit alone (kill), they reach the " +
		"command only as the terminate after the wait. Send SIGTERM, or a second signal, to stop at once. " +
		"Otherwise it has a group of its own, which SIGINT, SIGTERM, SIGHUP and SIGQUIT to " +
		"toolkit stop. An uncatchable kill (SIGKILL) of toolkit leaves behind children that ignore the " +
		"interrupt: toolkit cannot stop them any more."
}

// Run executes the command, captures warning/error cause, and returns the command exit code.
func (c *SoftCmd) Run(rt *runtime.Runtime) error {
	cmdArgs := c.Command
	if len(cmdArgs) > 0 && cmdArgs[0] == "--" {
		cmdArgs = cmdArgs[1:]
	}
	if len(cmdArgs) == 0 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("missing command to execute")}
	}
	title := c.Title
	if title == "" {
		title = "PGO"
	}

	var buf bytes.Buffer
	mw := io.MultiWriter(rt.Stdout, &buf)
	cmd := proc.Command(rt.Ctx, cmdArgs[0], cmdArgs[1:]...)
	cmd.Relay, cmd.StopTimeout = true, c.StopTimeout
	cmd.Stdin = rt.Stdin
	cmd.Stdout = mw
	cmd.Stderr = mw
	var log *teeLog
	if c.Log != "" {
		// as with tee, a log that cannot be written does not stop the command
		if f, ferr := os.Create(c.Log); ferr != nil {
			_, _ = fmt.Fprintf(rt.Stdout, "::warning title=%s::--log is not written: %v\n", title, ferr)
		} else {
			defer func() { _ = f.Close() }()
			// two writers mean two copying goroutines: they share the capture behind one lock
			shared := &lockedWriter{w: mw}
			log = &teeLog{w: f}
			cmd.Stdout = io.MultiWriter(shared, log)
			cmd.Stderr = shared
		}
	}
	err := cmd.Run()
	if log != nil && log.err != nil {
		_, _ = fmt.Fprintf(rt.Stdout, "::warning title=%s::--log is incomplete: %v\n", title, log.err)
	}

	status := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			status = runtime.ProcessExitCode(exitErr)
		} else {
			status = runtime.ExitFailure
			_, _ = fmt.Fprintf(mw, "%v\n", err)
		}
	}

	cause := ExtractCause(buf.String(), title, status)
	if cause != "" {
		if wErr := gha.WriteOutput(rt.OutputPath(), "cause", cause); wErr != nil {
			return wErr
		}
	}
	if status != 0 {
		return &runtime.ExitError{Code: status, Err: err, Printed: true}
	}
	return nil
}

// teeLog keeps the first failure of the --log file to itself and writes no more: an error returned to the
// copying of the command's output would stop the command.
type teeLog struct {
	w   io.Writer
	err error
}

func (t *teeLog) Write(p []byte) (int, error) {
	if t.err == nil {
		_, t.err = t.w.Write(p)
	}
	return len(p), nil
}

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// ExtractCause extracts warnings titled title and, on non-zero status, the first error line
// or last non-empty line (else "no output").
func ExtractCause(output, title string, status int) string {
	prefix := fmt.Sprintf("::warning title=%s::", title)
	var warnings []string
	var firstErr string
	lastLine := ""

	sc := bufio.NewScanner(strings.NewReader(output))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			warnings = append(warnings, rest)
		}
		if firstErr == "" && firstErrLineRe.MatchString(line) {
			firstErr = line
		}
		if strings.TrimSpace(line) != "" {
			lastLine = line
		}
	}

	warnPart := strings.Join(warnings, "; ")
	if status == 0 {
		return warnPart
	}
	reason := firstErr
	if reason == "" {
		reason = lastLine
	}
	if reason == "" {
		reason = "no output"
	}
	cause := fmt.Sprintf("exit %d: %s", status, reason)
	if warnPart != "" {
		cause += "; " + warnPart
	}
	return cause
}

// ReportCmd reports outcomes and causes from soft-failing steps without failing the job.
type ReportCmd struct {
	Title      string   `default:"PGO" help:"Warning annotation title." name:"title"`
	Steps      []string `help:"Step entry as name=outcome=cause (repeatable)." name:"step" sep:"none"`
	FromNeeds  string   `help:"GitHub Actions needs JSON whose job outputs carry failures." name:"from-needs"`
	OutputName string   `default:"pgo-failed" help:"Job output key read from each job in --from-needs." name:"output-name"`
}

// Run writes warning annotations, summary lines, and failed= output; never fails for reported steps.
func (c *ReportCmd) Run(rt *runtime.Runtime) error {
	title := c.Title
	if title == "" {
		title = "PGO"
	}
	var failed []string

	for _, spec := range c.Steps {
		parts := strings.SplitN(spec, "=", 3)
		if len(parts) < 2 {
			return &runtime.ExitError{
				Code: runtime.ExitUsage,
				Err:  fmt.Errorf("invalid --step %q (want name=outcome=cause)", spec),
			}
		}
		name := parts[0]
		outcome := parts[1]
		cause := ""
		if len(parts) == 3 {
			cause = parts[2]
		}
		if outcome != "failure" && outcome != "cancelled" && cause == "" {
			continue
		}
		detail := cause
		if detail == "" {
			detail = fmt.Sprintf("%s, see the step log", outcome)
		}
		line := fmt.Sprintf("%s: %s", name, detail)
		_, _ = fmt.Fprintf(rt.Stdout, "::warning title=%s::%s\n", title, line)
		if err := gha.AppendSummary(rt.SummaryPath(), "- WARNING: "+line); err != nil {
			return err
		}
		failed = append(failed, line)
	}

	if c.FromNeeds != "" {
		var needs map[string]struct {
			Outputs map[string]string `json:"outputs"`
		}
		if err := json.Unmarshal([]byte(c.FromNeeds), &needs); err != nil {
			return fmt.Errorf("parse --from-needs JSON: %w", err)
		}
		jobNames := make([]string, 0, len(needs))
		for k := range needs {
			jobNames = append(jobNames, k)
		}
		sort.Strings(jobNames)
		for _, job := range jobNames {
			val := strings.TrimSpace(needs[job].Outputs[c.OutputName])
			if val == "" {
				continue
			}
			line := fmt.Sprintf("%s: %s", job, val)
			_, _ = fmt.Fprintf(rt.Stdout, "::warning title=%s::%s\n", title, line)
			if err := gha.AppendSummary(rt.SummaryPath(), "- WARNING: "+line); err != nil {
				return err
			}
			failed = append(failed, line)
		}
	}

	return gha.WriteOutput(rt.OutputPath(), "failed", strings.Join(failed, " | "))
}
