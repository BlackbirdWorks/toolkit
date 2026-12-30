package golden

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/proc"
)

// The kinds of problem.
const (
	kindNoRecorder  = "no-recorder"
	kindNoFile      = "no-file"
	kindUnlisted    = "unlisted"
	kindAmbiguous   = "ambiguous"
	kindNotCompared = "not-compared"
	kindNotRecorded = "not-recorded"
)

type problem struct {
	Kind    string `json:"kind"`
	Path    string `json:"path,omitempty"`
	Entry   string `json:"entry,omitempty"`
	Message string `json:"message"`
}

type report struct {
	Recorded int       `json:"recorded"`
	Others   int       `json:"others"`
	Problems []problem `json:"problems"`
}

func (c *ManifestCmd) check(ctx context.Context) (report, error) {
	out, recorded, err := c.entries(ctx)
	if err != nil {
		return out, err
	}
	if c.Compared != "" {
		if err := compare(c.Root, c.Compared, recorded, &out); err != nil {
			return out, err
		}
	}
	return out, nil
}

// entries checks the manifest against the tracked files and returns the recorded ones.
func (c *ManifestCmd) entries(ctx context.Context) (report, map[string]bool, error) {
	out := report{Problems: []problem{}}
	cfg, err := loadConfig(c.Config)
	if err != nil {
		return out, nil, err
	}
	m, err := loadManifest(under(c.Root, cfg.Manifest))
	if err != nil {
		return out, nil, err
	}
	files, err := fixtures(ctx, c.Root, cfg)
	if err != nil {
		return out, nil, err
	}

	recorded := match(c.Root, cfg, m, files, &out)
	out.Recorded, out.Others = len(recorded), len(files)-len(recorded)
	return out, recorded, nil
}

// match adds the problems of the entries and files to out and returns the recorded files.
func match(root string, cfg config, m manifest, files []string, out *report) map[string]bool {
	matched := make(map[string][]string)
	recorded := make(map[string]bool)

	for _, e := range m.Entries {
		if e.recorded() && !isFile(under(root, filepath.Join(cfg.Recorders, e.Recorder))) {
			out.add(kindNoRecorder, "", e.Path, fmt.Sprintf("%s: there is no recorder %s",
				cfg.Manifest, filepath.ToSlash(filepath.Join(cfg.Recorders, e.Recorder))))
		}
		re, used := pattern(e.Path), false
		for _, name := range files {
			if !re.MatchString(name) {
				continue
			}
			used = true
			matched[name] = append(matched[name], e.Path)
			if e.recorded() {
				recorded[name] = true
			}
		}
		if !used {
			out.add(kindNoFile, "", e.Path, fmt.Sprintf("%s: %s matches no file", cfg.Manifest, e.Path))
		}
	}

	for _, name := range files {
		switch entries := matched[name]; {
		case len(entries) == 0:
			out.add(kindUnlisted, name, "", fmt.Sprintf("%s is not in %s: name its recorder, or say why it has none",
				name, cfg.Manifest))
		case len(entries) > 1:
			out.add(kindAmbiguous, name, "", fmt.Sprintf("%s matches several entries of %s: %s",
				name, cfg.Manifest, strings.Join(entries, ", ")))
		}
	}
	return recorded
}

// compare adds the differences between the recorded files and the ones listed in the file at path.
func compare(root, path string, recorded map[string]bool, out *report) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read compared paths: %w", err)
	}
	absRoot, err := filepath.Abs(root)
	if err == nil {
		absRoot, err = filepath.EvalSymlinks(absRoot)
	}
	if err != nil {
		return fmt.Errorf("resolve root: %w", err)
	}

	compared := make(map[string]bool)
	for _, line := range strings.Split(string(data), "\n") {
		name := strings.TrimSuffix(line, "\r")
		if name == "" {
			continue
		}
		if filepath.IsAbs(name) {
			if rel, err := filepath.Rel(absRoot, physical(name)); err == nil {
				name = rel
			}
		}
		compared[filepath.ToSlash(filepath.Clean(name))] = true
	}

	for _, name := range missingFrom(recorded, compared) {
		out.add(kindNotCompared, name, "", name+" is marked recorded and was not compared")
	}
	for _, name := range missingFrom(compared, recorded) {
		out.add(kindNotRecorded, name, "", name+" was compared and is not marked recorded")
	}
	return nil
}

// physical resolves the symlinks of the folders of an absolute path, as far as they exist. The last element is
// kept: a tracked symlink is a fixture under its own name.
func physical(path string) string {
	dir, base := filepath.Dir(path), filepath.Base(path)
	if dir == path {
		return path
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return filepath.Join(resolved, base)
	}
	return filepath.Join(physical(dir), base)
}

// missingFrom returns the sorted names of have that are not in other.
func missingFrom(have, other map[string]bool) []string {
	var names []string
	for name := range have {
		if !other[name] {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (r *report) add(kind, path, entry, message string) {
	r.Problems = append(r.Problems, problem{Kind: kind, Path: path, Entry: entry, Message: message})
}

// fixtures lists the files tracked by git under root that the config selects.
func fixtures(ctx context.Context, root string, cfg config) ([]string, error) {
	listed, err := proc.Command(ctx, "git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		return nil, fmt.Errorf("list the tracked files of %s: %w", root, err)
	}
	include, exclude := patterns(cfg.Files), patterns(cfg.Exclude)

	var files []string
	for _, name := range strings.Split(string(listed), "\x00") {
		if name != "" && matchesAny(include, name) && !matchesAny(exclude, name) {
			files = append(files, name)
		}
	}
	// An unmerged file is listed once for each index stage, one after the other.
	return slices.Compact(files), nil
}

var stars = regexp.MustCompile(`\*\*|\*`)

// pattern compiles a glob: `*` matches within a folder, `**` across folders, everything else is literal.
func pattern(glob string) *regexp.Regexp {
	var expr strings.Builder
	expr.WriteString(`\A`)
	last := 0
	for _, at := range stars.FindAllStringIndex(glob, -1) {
		expr.WriteString(regexp.QuoteMeta(glob[last:at[0]]))
		if at[1]-at[0] == 2 {
			expr.WriteString(`.*`)
		} else {
			expr.WriteString(`[^/]*`)
		}
		last = at[1]
	}
	expr.WriteString(regexp.QuoteMeta(glob[last:]))
	expr.WriteString(`\z`)
	return regexp.MustCompile(expr.String())
}

func patterns(globs []string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(globs))
	for _, glob := range globs {
		out = append(out, pattern(glob))
	}
	return out
}

func matchesAny(res []*regexp.Regexp, name string) bool {
	return slices.ContainsFunc(res, func(re *regexp.Regexp) bool { return re.MatchString(name) })
}

// under resolves a path of the config against root.
func under(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(root, path)
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}
