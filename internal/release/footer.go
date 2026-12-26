package release

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// NotesFooterCmd writes the file that `goreleaser release --release-footer` reads.
type NotesFooterCmd struct {
	Title string   `help:"Heading of the section." name:"title" required:""`
	Note  string   `help:"Sentence below the heading." name:"note"`
	Empty string   `default:"not measured" help:"Block text when there is no report file." name:"empty"`
	Out   string   `help:"Output file." name:"out" required:""`
	Globs []string `arg:"" help:"Report files or globs; may match nothing." name:"glob" optional:""`
}

// Run writes the footer and prints the number of report files used (empty files are skipped). No report is not a failure.
func (c *NotesFooterCmd) Run(rt *runtime.Runtime) error {
	var files []string
	for _, g := range c.Globs {
		matches, err := filepath.Glob(g)
		if err != nil {
			return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("glob %q: %w", g, err)}
		}
		files = append(files, matches...)
	}
	slices.SortFunc(files, func(a, b string) int {
		return cmp.Or(cmp.Compare(filepath.Base(a), filepath.Base(b)), cmp.Compare(a, b))
	})
	files = slices.Compact(files)

	var body strings.Builder
	used := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			// a report never gates a release
			_, _ = fmt.Fprintf(rt.Stdout, "::warning::report not used: %v\n", err)
			continue
		}
		if len(data) == 0 {
			continue
		}
		used++
		body.Write(data)
		if len(data) > 0 && data[len(data)-1] != '\n' {
			body.WriteByte('\n')
		}
	}
	text := body.String()
	if used == 0 {
		text = c.Empty + "\n"
	}
	out := "### " + c.Title + "\n"
	if c.Note != "" {
		out += c.Note + "\n"
	}
	fence := fenceFor(text)
	out += fence + "\n" + text + fence + "\n"
	if err := os.WriteFile(c.Out, []byte(out), 0o644); err != nil {
		return fmt.Errorf("write footer: %w", err)
	}
	_, err := fmt.Fprintf(rt.Stdout, "%d report files used\n", used)
	return err
}

// fenceFor is a code fence that nothing in text can close.
func fenceFor(text string) string {
	longest, run := 0, 0
	for _, r := range text {
		if r != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	return strings.Repeat("`", max(3, longest+1))
}
