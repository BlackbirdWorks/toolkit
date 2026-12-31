package golden

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// command is one recorder: files to place, steps to run and the fixtures they give.
type command struct {
	Name    string     `yaml:"name"`
	Copy    []copySpec `yaml:"copy"`
	Steps   []step     `yaml:"steps"`
	Outputs []output   `yaml:"outputs"`
}

// copySpec places a file or folder for the time of one command.
type copySpec struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
}

type step struct {
	Run     []string `yaml:"run"`
	Dir     string   `yaml:"dir"`
	Env     []string `yaml:"env"`
	Stdin   string   `yaml:"stdin"`
	Stdout  string   `yaml:"stdout"`
	Capture string   `yaml:"capture"`
}

// output compares recorded fixtures of the tree with new ones. Path names a file, a folder (it ends
// with `/`) or the files of one folder by a glob; From is the new file, or the folder of new files.
type output struct {
	Path    string   `yaml:"path"`
	From    string   `yaml:"from"`
	Exclude []string `yaml:"exclude"`
	// IgnoreExtra checks only the fixtures that the tree holds, not further files of From.
	IgnoreExtra bool `yaml:"ignoreExtra"`
}

// DriftCmd runs the recorders and reports the fixtures that differ from the tree.
type DriftCmd struct {
	runFlags
}

// RefreshCmd runs the recorders and writes the fixtures that differ into the tree.
type RefreshCmd struct {
	runFlags
}

type runFlags struct {
	Config string   `required:"" help:"YAML file of the golden fixtures." name:"config"`
	Root   string   `default:"." help:"Repository root that the paths of the config are relative to." name:"root"`
	Ref    string   `help:"Value of {ref}: the version to record from (default: the content of refFile)." name:"ref"`
	Only   []string `help:"Run only these commands; the manifest is then not checked." name:"only"`
	JSON   bool     `help:"Write the result as JSON on stdout; command output goes to stderr." name:"json"`
}

// Run compares. It exits 1 on any difference or failure and 2 when the config cannot be used.
func (c *DriftCmd) Run(rt *runtime.Runtime) error { return c.run(rt, false) }

// Run records. It exits 1 when a command fails or a fixture cannot be recorded, and 2 when the
// config cannot be used.
func (c *RefreshCmd) Run(rt *runtime.Runtime) error { return c.run(rt, true) }

// The states of a line of the result.
const (
	stateSame     = "same"
	stateRecorded = "recorded"
	stateFail     = "FAIL"
)

type fileResult struct {
	State   string `json:"state"`
	Command string `json:"command,omitempty"`
	Path    string `json:"path,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

type runReport struct {
	Results []fileResult `json:"results"`
	Failed  int          `json:"failed"`
}

type recorder struct {
	rt       *runtime.Runtime
	flags    runFlags
	record   bool
	cfg      config
	vars     map[string]string
	ignore   *regexp.Regexp
	compared map[string]bool
	report   runReport
}

func (c *runFlags) run(rt *runtime.Runtime, record bool) error {
	r := &recorder{rt: rt, flags: *c, record: record, compared: map[string]bool{},
		report: runReport{Results: []fileResult{}}}
	if err := r.load(); err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}
	work, err := os.MkdirTemp("", "golden-")
	if err != nil {
		return fmt.Errorf("create work directory: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	r.vars["work"] = work

	if err := r.all(rt.Ctx); err != nil {
		return r.written(err)
	}
	if c.JSON {
		enc := json.NewEncoder(rt.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(r.report); err != nil {
			return r.written(fmt.Errorf("write report: %w", err))
		}
	}
	if r.report.Failed > 0 {
		return &runtime.ExitError{
			Code: runtime.ExitFailure,
			Err:  fmt.Errorf("%d golden checks failed", r.report.Failed),
		}
	}
	return nil
}

// written adds to the error of a run that did not finish how many fixtures it had already written.
func (r *recorder) written(err error) error {
	n := 0
	for _, res := range r.report.Results {
		if res.State == stateRecorded {
			n++
		}
	}
	if n == 0 {
		return err
	}
	return fmt.Errorf("fixtures written before the run stopped: %d: %w", n, err)
}

func (r *recorder) load() error {
	cfg := &r.cfg
	if err := decodeFile(r.flags.Config, cfg); err != nil {
		return err
	}
	if len(cfg.Commands) == 0 {
		return fmt.Errorf("%s: commands lists no recorder", r.flags.Config)
	}
	names := map[string]bool{}
	for _, c := range cfg.Commands {
		if !filepath.IsLocal(c.Name) || names[c.Name] {
			return fmt.Errorf("%s: command name %q is empty, repeated or no file name", r.flags.Config, c.Name)
		}
		names[c.Name] = true
	}
	for _, c := range append(slices.Clone(cfg.Commands), command{Name: "setup", Steps: cfg.Setup}) {
		for _, s := range c.Steps {
			if len(s.Run) == 0 {
				return fmt.Errorf("%s: a step of %s has nothing to run", r.flags.Config, c.Name)
			}
		}
		for _, o := range c.Outputs {
			if !filepath.IsLocal(o.Path) {
				return fmt.Errorf("%s: output %q of %s is no path below the root", r.flags.Config, o.Path, c.Name)
			}
		}
	}
	for _, name := range r.flags.Only {
		if !names[name] {
			return fmt.Errorf("%s has no command %q", r.flags.Config, name)
		}
	}
	if cfg.Ignore != "" {
		re, err := regexp.Compile(cfg.Ignore)
		if err != nil {
			return fmt.Errorf("%s: ignore: %w", r.flags.Config, err)
		}
		r.ignore = re
	}
	root, err := filepath.Abs(r.flags.Root)
	if err != nil {
		return fmt.Errorf("resolve root: %w", err)
	}
	ref := r.flags.Ref
	if ref == "" && cfg.RefFile != "" {
		data, err := os.ReadFile(under(root, cfg.RefFile))
		if err != nil {
			return fmt.Errorf("read refFile: %w", err)
		}
		ref = strings.TrimSpace(string(data))
	}
	r.flags.Root = root
	r.vars = map[string]string{"root": root, "ref": ref}
	return nil
}

func (r *recorder) all(ctx context.Context) error {
	for _, s := range r.cfg.Setup {
		if err := r.step(ctx, s); err != nil {
			return r.add(stateFail, "setup", "", err.Error())
		}
	}
	for _, c := range r.cfg.Commands {
		if len(r.flags.Only) > 0 && !slices.Contains(r.flags.Only, c.Name) {
			continue
		}
		if err := r.command(ctx, c); err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if r.cfg.Manifest == "" || len(r.flags.Only) > 0 {
		return nil
	}
	return r.manifest(ctx)
}

// command runs one recorder. A recorder that fails leaves every output unrecorded.
func (r *recorder) command(ctx context.Context, c command) (err error) {
	// a new directory each time: no recorder passes on the files of another
	if r.vars["out"], err = os.MkdirTemp(r.vars["work"], "out-"); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	var placed []string
	defer func() {
		for _, p := range placed {
			if rmErr := os.RemoveAll(p); rmErr != nil {
				err = errors.Join(err, fmt.Errorf("remove a placed copy: %w", rmErr))
			}
		}
	}()

	failure := func() error {
		for _, spec := range c.Copy {
			to := under(r.flags.Root, r.expand(spec.To))
			if _, statErr := os.Lstat(to); !errors.Is(statErr, fs.ErrNotExist) {
				return fmt.Errorf("copy to %s: it exists already", to)
			}
			placed = append(placed, to)
			if copyErr := place(under(r.flags.Root, r.expand(spec.From)), to); copyErr != nil {
				return copyErr
			}
		}
		for _, s := range c.Steps {
			if stepErr := r.step(ctx, s); stepErr != nil {
				return stepErr
			}
		}
		return nil
	}()
	if failure != nil {
		if err := r.add(stateFail, c.Name, "", "did not run: "+failure.Error()); err != nil {
			return err
		}
	}
	for _, o := range c.Outputs {
		if err := r.output(ctx, c.Name, o, failure == nil); err != nil {
			return err
		}
	}
	return nil
}

func place(from, to string) error {
	info, err := os.Stat(from)
	if err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	if err = os.MkdirAll(filepath.Dir(to), 0o750); err != nil {
		return fmt.Errorf("copy: %w", err)
	}
	if info.IsDir() {
		err = os.CopyFS(to, os.DirFS(from))
	} else {
		err = runtime.CopyFile(from, to, info.Mode().Perm())
	}
	if err != nil {
		return fmt.Errorf("copy %s: %w", from, err)
	}
	return nil
}

func (r *recorder) expand(s string) string {
	pairs := make([]string, 0, 2*len(r.vars))
	for name, value := range r.vars {
		pairs = append(pairs, "{"+name+"}", value)
	}
	return strings.NewReplacer(pairs...).Replace(s)
}

func (r *recorder) expandAll(list []string) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = r.expand(s)
	}
	return out
}

// step runs one program. Its paths are relative to the root.
func (r *recorder) step(ctx context.Context, s step) (err error) {
	argv := r.expandAll(s.Run)
	cmd := proc.Command(ctx, argv[0], argv[1:]...)
	cmd.Dir = under(r.flags.Root, r.expand(s.Dir))
	cmd.Env = append(append(os.Environ(), r.expandAll(r.cfg.Env)...), r.expandAll(s.Env)...)
	cmd.Stdout, cmd.Stderr = r.rt.Stdout, r.rt.Stderr
	if r.flags.JSON {
		cmd.Stdout = r.rt.Stderr
	}
	if s.Stdin != "" {
		in, openErr := os.Open(under(r.flags.Root, r.expand(s.Stdin)))
		if openErr != nil {
			return fmt.Errorf("stdin: %w", openErr)
		}
		defer func() { _ = in.Close() }()
		cmd.Stdin = in
	}
	var captured bytes.Buffer
	switch {
	case s.Capture != "":
		cmd.Stdout = &captured
	case s.Stdout != "":
		out, createErr := os.Create(under(r.flags.Root, r.expand(s.Stdout)))
		if createErr != nil {
			return fmt.Errorf("stdout: %w", createErr)
		}
		defer func() { err = errors.Join(err, out.Close()) }()
		cmd.Stdout = out
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", strings.Join(argv, " "), err)
	}
	if s.Capture != "" {
		r.vars[s.Capture] = strings.TrimSpace(captured.String())
	}
	return nil
}

// pairs returns the recorded and new file of every fixture of an output, by the slash path of the fixture.
func (r *recorder) pairs(ctx context.Context, o output) (map[string]string, []string, error) {
	name := path.Clean(filepath.ToSlash(o.Path))
	dir := strings.HasSuffix(o.Path, "/")
	glob := strings.Contains(name, "*")
	from := r.expand(o.From)
	if from == "" {
		from = r.vars["out"]
		if !glob {
			from = filepath.Join(from, path.Base(name))
		}
	}
	from = under(r.flags.Root, from)
	if !dir && !glob {
		return map[string]string{name: from}, []string{name}, nil
	}

	base, match := name, pattern(name+"/**")
	if glob {
		base, match = path.Dir(name), pattern(name)
	}
	found := map[string]string{}
	var names []string
	add := func(fixture string) {
		rel := strings.TrimPrefix(fixture, base+"/")
		if !match.MatchString(fixture) || matchesAny(patterns(o.Exclude), rel) {
			return
		}
		if _, ok := found[fixture]; !ok {
			found[fixture] = filepath.Join(from, filepath.FromSlash(rel))
			names = append(names, fixture)
		}
	}
	sides := []string{under(r.flags.Root, filepath.FromSlash(base))}
	if !o.IgnoreExtra {
		sides = append(sides, from)
	}
	for _, side := range sides {
		err := filepath.WalkDir(side, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(side, p)
			if err != nil {
				return err
			}
			add(path.Join(base, filepath.ToSlash(rel)))
			return ctx.Err()
		})
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, nil, fmt.Errorf("list %s: %w", side, err)
		}
	}
	slices.Sort(names)
	return found, names, nil
}

func (r *recorder) output(ctx context.Context, command string, o output, ran bool) error {
	files, names, err := r.pairs(ctx, o)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		return r.add(stateFail, command, o.Path, "no file in the tree and none recorded")
	}
	for _, name := range names {
		state, detail := stateFail, "no rows were recorded"
		if ran {
			state, detail = r.file(under(r.flags.Root, filepath.FromSlash(name)), files[name])
		}
		if isFile(under(r.flags.Root, filepath.FromSlash(name))) {
			r.compared[name] = true
		}
		if err := r.add(state, command, name, detail); err != nil {
			return err
		}
	}
	return nil
}

// file compares one fixture with its new content and, when recording, writes it.
func (r *recorder) file(tree, recorded string) (state, detail string) {
	have, err := os.ReadFile(recorded)
	if err != nil {
		return stateFail, "no rows were recorded"
	}
	want, err := os.ReadFile(tree)
	if errors.Is(err, fs.ErrNotExist) {
		return stateFail, "the recorder writes it and the tree does not hold it"
	}
	if err != nil {
		return stateFail, err.Error()
	}
	diff := r.difference(want, have)
	switch {
	case diff == "":
		return stateSame, ""
	case !r.record:
		return stateFail, diff
	}
	if err := runtime.CopyFile(recorded, tree, 0o644); err != nil {
		return stateFail, "could not be written: " + err.Error()
	}
	return stateRecorded, ""
}

// difference describes the first line that differs, leaving out the ignored lines.
func (r *recorder) difference(tree, recorded []byte) string {
	lines := func(data []byte) []string {
		text := strings.TrimSuffix(string(data), "\n")
		if text == "" {
			return nil
		}
		all := strings.Split(text, "\n")
		return slices.DeleteFunc(all, func(l string) bool { return r.ignore != nil && r.ignore.MatchString(l) })
	}
	a, b := lines(tree), lines(recorded)
	for i := range max(len(a), len(b)) {
		if i < len(a) && i < len(b) && a[i] == b[i] {
			continue
		}
		return fmt.Sprintf("differs at compared line %d: tree %s, recorded %s", i+1, quote(a, i), quote(b, i))
	}
	return ""
}

func quote(lines []string, i int) string {
	const limit = 200
	if i >= len(lines) {
		return "ends"
	}
	s := fmt.Sprintf("%q", lines[i])
	if len(s) > limit {
		s = s[:limit] + "..."
	}
	return s
}

// manifest checks that the compared fixtures are the ones that the manifest marks recorded.
func (r *recorder) manifest(ctx context.Context) error {
	check := ManifestCmd{Config: r.flags.Config, Root: r.flags.Root}
	rep, recorded, err := check.entries(ctx)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}
	for _, name := range missingFrom(recorded, r.compared) {
		rep.add(kindNotCompared, name, "", name+" is marked recorded and was not compared")
	}
	for _, name := range missingFrom(r.compared, recorded) {
		rep.add(kindNotRecorded, name, "", name+" was compared and is not marked recorded")
	}
	for _, p := range rep.Problems {
		if err := r.add(stateFail, "manifest", p.Path, p.Message); err != nil {
			return err
		}
	}
	if len(rep.Problems) == 0 {
		return r.add(stateSame, "manifest", "", "the compared files are the recorded ones")
	}
	return nil
}

// add keeps one line of the result and prints it unless the result is written as JSON.
func (r *recorder) add(state, command, file, detail string) error {
	r.report.Results = append(r.report.Results, fileResult{State: state, Command: command, Path: file, Detail: detail})
	if state == stateFail {
		r.report.Failed++
	}
	if r.flags.JSON {
		return nil
	}
	w := r.rt.Stdout
	what := file
	if what == "" {
		what = command
	}
	line := fmt.Sprintf("%-4s %s", state, what)
	if detail != "" {
		line += ": " + detail
	}
	if _, err := fmt.Fprintln(w, line); err != nil {
		return fmt.Errorf("write result: %w", err)
	}
	return nil
}
