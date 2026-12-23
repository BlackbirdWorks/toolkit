// Package ciok evaluates GitHub Actions job results JSON as a single required gate.
package ciok

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd evaluates GitHub Actions job results and fails unless every required job succeeded.
type Cmd struct {
	Needs          string   `env:"NEEDS" help:"JSON object of GitHub Actions needs or JSON array of result strings; use '-' for stdin." name:"needs"`
	AllowSkipped   bool     `help:"Treat skipped jobs as passing (required for path-filtered workflows)." name:"allow-skipped"`
	Exclude        []string `help:"Job names to ignore when evaluating a needs object." name:"exclude"`
	OutputComplete bool     `help:"Write complete=true|false to GITHUB_OUTPUT, emit a warning if incomplete, and exit 0." name:"output-complete"`
	Summary        bool     `help:"Append a Markdown status table to GITHUB_STEP_SUMMARY." name:"summary"`
}

type jobResult struct {
	Name   string
	Result string
}

// Run executes the ci-ok gate check.
func (c *Cmd) Run(rt *runtime.Runtime) error {
	raw := c.Needs
	if raw == "-" {
		data, err := io.ReadAll(rt.Stdin)
		if err != nil {
			return fmt.Errorf("read needs from stdin: %w", err)
		}
		raw = string(data)
	}
	if strings.TrimSpace(raw) == "" {
		gha.ErrorAnnotation(rt.Stdout, "", "ci-ok received empty needs JSON")
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New("needs JSON is empty"), Printed: true}
	}

	jobs, err := parseNeeds(raw, c.Exclude)
	if err != nil {
		gha.ErrorAnnotation(rt.Stdout, "", fmt.Sprintf("ci-ok received invalid needs JSON: %v", err))
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
	}
	if len(jobs) == 0 {
		msg := "ci-ok found zero jobs to evaluate after exclusions"
		gha.ErrorAnnotation(rt.Stdout, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}

	var bad []string
	for _, j := range jobs {
		_, _ = fmt.Fprintf(rt.Stdout, "%s: %s\n", j.Name, j.Result)
		if !isPassing(j.Result, c.AllowSkipped) {
			bad = append(bad, fmt.Sprintf("%s=%s", j.Name, j.Result))
		}
	}

	ok := len(bad) == 0
	outVal := "true"
	if !ok {
		outVal = "false"
	}
	if err := gha.WriteOutputs(rt.OutputPath(), map[string]string{
		"ok":       outVal,
		"complete": outVal,
	}); err != nil {
		return err
	}

	if c.Summary {
		if err := gha.AppendSummary(rt.SummaryPath(), formatSummary(jobs, c.AllowSkipped)); err != nil {
			return err
		}
	}

	if !ok {
		msg := fmt.Sprintf("one or more jobs did not pass: %s", strings.Join(bad, ", "))
		if c.OutputComplete {
			gha.WarningAnnotation(rt.Stdout, msg)
			return nil
		}
		gha.ErrorAnnotation(rt.Stdout, "", msg)
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg), Printed: true}
	}

	return nil
}

func parseNeeds(raw string, exclude []string) ([]jobResult, error) {
	trimmed := bytes.TrimSpace([]byte(raw))
	if len(trimmed) == 0 {
		return nil, errors.New("empty JSON")
	}

	excluded := make(map[string]struct{}, len(exclude))
	for _, name := range exclude {
		excluded[name] = struct{}{}
	}

	switch trimmed[0] {
	case '{':
		var obj map[string]struct {
			Result string `json:"result"`
		}
		if err := json.Unmarshal(trimmed, &obj); err != nil {
			return nil, fmt.Errorf("parse needs object: %w", err)
		}
		jobs := make([]jobResult, 0, len(obj))
		for name, entry := range obj {
			if _, skip := excluded[name]; skip {
				continue
			}
			result := strings.TrimSpace(entry.Result)
			if result == "" {
				result = "unknown"
			}
			jobs = append(jobs, jobResult{Name: name, Result: result})
		}
		sort.Slice(jobs, func(i, j int) bool {
			return jobs[i].Name < jobs[j].Name
		})
		return jobs, nil
	case '[':
		var arr []string
		if err := json.Unmarshal(trimmed, &arr); err != nil {
			return nil, fmt.Errorf("parse needs array: %w", err)
		}
		jobs := make([]jobResult, 0, len(arr))
		for i, res := range arr {
			name := fmt.Sprintf("job-%d", i)
			result := strings.TrimSpace(res)
			if result == "" {
				result = "unknown"
			}
			jobs = append(jobs, jobResult{Name: name, Result: result})
		}
		return jobs, nil
	default:
		return nil, fmt.Errorf("expected JSON object or array, got %q", trimmed[0])
	}
}

func isPassing(result string, allowSkipped bool) bool {
	if result == "success" {
		return true
	}
	return allowSkipped && result == "skipped"
}

func formatSummary(jobs []jobResult, allowSkipped bool) string {
	var b strings.Builder
	b.WriteString("### CI gate (`ci-ok`)\n\n| Job | Result | Status |\n|---|---|---|\n")
	for _, j := range jobs {
		status := "FAIL"
		if isPassing(j.Result, allowSkipped) {
			status = "PASS"
		}
		_, _ = fmt.Fprintf(&b, "| `%s` | `%s` | %s |\n", j.Name, j.Result, status)
	}
	return b.String()
}
