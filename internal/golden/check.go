package golden

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"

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
	type entryResult struct {
		firstHit   int
		extraHits  []int
		noRecorder bool
	}
	results := make([]entryResult, len(m.Entries))
	addHit := func(res *entryResult, fi int) {
		if res.firstHit < 0 {
			res.firstHit = fi
			return
		}
		res.extraHits = append(res.extraHits, fi)
	}
	evalOne := func(idx int) {
		e := m.Entries[idx]
		res := entryResult{firstHit: -1}
		if e.recorded() && !isFile(under(root, filepath.Join(cfg.Recorders, e.Recorder))) {
			res.noRecorder = true
		}
		switch {
		case !strings.ContainsRune(e.Path, '*'):
			for fi, name := range files {
				if name == e.Path {
					res.firstHit = fi
					break
				}
			}
		case !strings.Contains(e.Path, "**"):
			for fi, name := range files {
				if matchSingleStar(e.Path, name) {
					addHit(&res, fi)
				}
			}
		default:
			re := pattern(e.Path)
			for fi, name := range files {
				if re.MatchString(name) {
					addHit(&res, fi)
				}
			}
		}
		results[idx] = res
	}
	if len(m.Entries) > 1 && len(files) > 32 {
		workers := min(len(m.Entries), max(1, goruntime.GOMAXPROCS(0)))
		jobs := make(chan int, len(m.Entries))
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for idx := range jobs {
					evalOne(idx)
				}
			}()
		}
		for idx := range m.Entries {
			jobs <- idx
		}
		close(jobs)
		wg.Wait()
	} else {
		for idx := range m.Entries {
			evalOne(idx)
		}
	}

	hitCount := make([]int, len(files))
	firstEntry := make([]int, len(files))
	var multi map[int][]string
	recorded := make(map[string]bool, len(files))
	recordHit := func(idx int, e entry, fi int) {
		switch hitCount[fi] {
		case 0:
			firstEntry[fi] = idx
		case 1:
			if multi == nil {
				multi = make(map[int][]string)
			}
			multi[fi] = []string{m.Entries[firstEntry[fi]].Path, e.Path}
		default:
			multi[fi] = append(multi[fi], e.Path)
		}
		hitCount[fi]++
		if e.recorded() {
			recorded[files[fi]] = true
		}
	}
	for idx, e := range m.Entries {
		res := results[idx]
		if res.noRecorder {
			out.add(kindNoRecorder, "", e.Path, fmt.Sprintf("%s: there is no recorder %s",
				cfg.Manifest, filepath.ToSlash(filepath.Join(cfg.Recorders, e.Recorder))))
		}
		if res.firstHit < 0 {
			out.add(kindNoFile, "", e.Path, fmt.Sprintf("%s: %s matches no file", cfg.Manifest, e.Path))
			continue
		}
		recordHit(idx, e, res.firstHit)
		for _, fi := range res.extraHits {
			recordHit(idx, e, fi)
		}
	}

	for fi, name := range files {
		switch hitCount[fi] {
		case 0:
			out.add(kindUnlisted, name, "", fmt.Sprintf("%s is not in %s: name its recorder, or say why it has none",
				name, cfg.Manifest))
		case 1:
		default:
			out.add(kindAmbiguous, name, "", fmt.Sprintf("%s matches several entries of %s: %s",
				name, cfg.Manifest, strings.Join(multi[fi], ", ")))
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

func matchSingleStar(glob, name string) bool {
	gi, ni := 0, 0
	starG, starN := -1, -1
	for ni < len(name) {
		switch {
		case gi < len(glob) && glob[gi] == '*':
			starG, starN = gi, ni
			gi++
		case gi < len(glob) && glob[gi] == name[ni]:
			gi++
			ni++
		case starG >= 0 && name[starN] != '/':
			starN++
			ni = starN
			gi = starG + 1
		default:
			return false
		}
	}
	for gi < len(glob) && glob[gi] == '*' {
		gi++
	}
	return gi == len(glob)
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
