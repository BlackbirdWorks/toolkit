package coverage

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/mod/modfile"
	"golang.org/x/tools/cover"
)

var (
	errNoInputs       = errors.New("no input coverage profiles given")
	errNoCoverageData = errors.New("no coverage data found in input files")
	errModeMismatch   = errors.New("profile mode does not match earlier mode")
)

// Block represents a single Go coverage profile block.
type Block struct {
	File      string
	StartLine int
	StartCol  int
	EndLine   int
	EndCol    int
	NumStmts  int
}

type blockCounts struct {
	counts map[Block]int64
	keys   []Block
	mode   string
}

type fileStat struct {
	hits         map[int]int64
	stmtsTotal   int
	stmtsCovered int
}

// ExpandProfiles resolves files, globs, and directories (up to depth 2 for *.out,
// skipping report/ and coverage-report/) into a deterministic list of profile paths.
func ExpandProfiles(inputs []string) ([]string, error) {
	if len(inputs) == 0 {
		return nil, errNoInputs
	}
	seen := make(map[string]struct{})
	var out []string
	add := func(p string) {
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}

	for _, raw := range inputs {
		info, err := os.Stat(raw)
		if err == nil {
			if !info.IsDir() {
				add(raw)
				continue
			}
			walkErr := filepath.WalkDir(raw, func(p string, d fs.DirEntry, wErr error) error {
				if wErr != nil {
					return wErr
				}
				rel, rErr := filepath.Rel(raw, p)
				if rErr != nil {
					return rErr
				}
				depth := 0
				if rel != "." {
					depth = strings.Count(rel, string(filepath.Separator)) + 1
				}
				if d.IsDir() {
					name := d.Name()
					if name == "report" || name == "coverage-report" || depth > 2 {
						return filepath.SkipDir
					}
					return nil
				}
				if depth <= 2 && strings.HasSuffix(d.Name(), ".out") {
					add(p)
				}
				return nil
			})
			if walkErr != nil {
				return nil, fmt.Errorf("walk profile dir %s: %w", raw, walkErr)
			}
			continue
		}

		if strings.ContainsAny(raw, "*?[") {
			matches, gErr := filepath.Glob(raw)
			if gErr != nil {
				return nil, fmt.Errorf("glob %q: %w", raw, gErr)
			}
			sort.Strings(matches)
			for _, m := range matches {
				if fi, sErr := os.Stat(m); sErr == nil && !fi.IsDir() {
					add(m)
				}
			}
			continue
		}
		return nil, fmt.Errorf("profile path %s: %w", raw, err)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil, errNoInputs
	}
	return out, nil
}

// DiscoverModules finds go.mod files under root and maps module path -> repo-relative directory.
func DiscoverModules(root string) (map[string]string, error) {
	mods := make(map[string]string)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "node_modules", "vendor", "testdata":
				if p != root {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if d.Name() != "go.mod" {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		mp := modfile.ModulePath(data)
		if mp == "" {
			return nil
		}
		rel, err := filepath.Rel(root, filepath.Dir(p))
		if err != nil {
			return err
		}
		mods[mp] = filepath.ToSlash(rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return mods, nil
}

// ToRepoPath maps a Go import path file reference to a repo-relative slash path
// using the longest matching module path in mods.
func ToRepoPath(importFile string, mods map[string]string) (string, bool) {
	if strings.HasPrefix(importFile, "./") {
		return strings.TrimPrefix(importFile, "./"), true
	}
	best := ""
	for mp := range mods {
		if importFile == mp ||
			(len(importFile) > len(mp) && importFile[len(mp)] == '/' && strings.HasPrefix(importFile, mp)) {
			if len(mp) > len(best) {
				best = mp
			}
		}
	}
	if best == "" {
		return "", false
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(importFile, best), "/")
	dir := mods[best]
	if dir == "." || dir == "" {
		return rel, true
	}
	return dir + "/" + rel, true
}

type parsedProfileFile struct {
	path     string
	profiles []*cover.Profile
	mode     string
	err      error
}

func readProfiles(paths []string, mods map[string]string, strictMode bool) (*blockCounts, error) {
	parsed := make([]parsedProfileFile, len(paths))
	parseOne := func(i int) {
		p := paths[i]
		profs, err := cover.ParseProfiles(p)
		if err != nil {
			parsed[i] = parsedProfileFile{path: p, err: fmt.Errorf("parse profile %s: %w", p, err)}
			return
		}
		var mode string
		if len(profs) == 0 {
			m, mErr := readProfileMode(p)
			if mErr != nil {
				parsed[i] = parsedProfileFile{path: p, err: mErr}
				return
			}
			mode = m
		}
		parsed[i] = parsedProfileFile{path: p, profiles: profs, mode: mode}
	}

	if len(paths) <= 1 {
		for i := range paths {
			parseOne(i)
		}
	} else {
		workers := min(len(paths), max(1, goruntime.GOMAXPROCS(0)))
		jobs := make(chan int, len(paths))
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for i := range jobs {
					parseOne(i)
				}
			}()
		}
		for i := range paths {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
	}

	maxBlocks := 0
	for i := range parsed {
		blocks := 0
		for _, prof := range parsed[i].profiles {
			blocks += len(prof.Blocks)
		}
		if blocks > maxBlocks {
			maxBlocks = blocks
		}
	}
	bc := &blockCounts{
		counts: make(map[Block]int64, maxBlocks),
		keys:   make([]Block, 0, maxBlocks),
	}
	for i := range parsed {
		pf := &parsed[i]
		if pf.err != nil {
			return nil, pf.err
		}
		if len(pf.profiles) == 0 {
			if pf.mode != "" {
				if err := recordMode(bc, pf.path, pf.mode, strictMode); err != nil {
					return nil, err
				}
			}
			continue
		}
		for _, prof := range pf.profiles {
			if err := recordMode(bc, pf.path, prof.Mode, strictMode); err != nil {
				return nil, err
			}
			fileName := prof.FileName
			if mods != nil {
				rel, ok := ToRepoPath(fileName, mods)
				if !ok {
					return nil, fmt.Errorf("%s: file outside known modules: %s", pf.path, fileName)
				}
				fileName = rel
			}
			for _, pb := range prof.Blocks {
				blk := Block{
					File:      fileName,
					StartLine: pb.StartLine,
					StartCol:  pb.StartCol,
					EndLine:   pb.EndLine,
					EndCol:    pb.EndCol,
					NumStmts:  pb.NumStmt,
				}
				if _, exists := bc.counts[blk]; !exists {
					bc.keys = append(bc.keys, blk)
				}
				bc.counts[blk] += int64(pb.Count)
			}
		}
	}
	if bc.mode == "" {
		return nil, fmt.Errorf("%w (%d file(s) provided)", errNoCoverageData, len(paths))
	}
	if !strictMode {
		bc.mode = "atomic"
	}
	sortBlocks(bc.keys)
	return bc, nil
}

func recordMode(bc *blockCounts, path, mode string, strictMode bool) error {
	if bc.mode == "" {
		bc.mode = mode
		return nil
	}
	if strictMode && bc.mode != mode {
		return fmt.Errorf("%s: %q vs %q: %w", path, mode, bc.mode, errModeMismatch)
	}
	return nil
}

func readProfileMode(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if rest, ok := strings.CutPrefix(line, "mode:"); ok {
			return strings.TrimSpace(rest), nil
		}
	}
	return "", sc.Err()
}

func sortBlocks(blocks []Block) {
	sort.Slice(blocks, func(i, j int) bool {
		a, b := blocks[i], blocks[j]
		if a.File != b.File {
			return a.File < b.File
		}
		if a.StartLine != b.StartLine {
			return a.StartLine < b.StartLine
		}
		if a.StartCol != b.StartCol {
			return a.StartCol < b.StartCol
		}
		if a.EndLine != b.EndLine {
			return a.EndLine < b.EndLine
		}
		if a.EndCol != b.EndCol {
			return a.EndCol < b.EndCol
		}
		return a.NumStmts < b.NumStmts
	})
}

func writeMergedProfile(
	w io.Writer,
	mode string,
	bc *blockCounts,
	prefixDotSlash bool,
	keep map[string]struct{},
) error {
	bw := bufio.NewWriter(w)
	buf := make([]byte, 0, 128)
	buf = append(buf, "mode: "...)
	buf = append(buf, mode...)
	buf = append(buf, '\n')
	if _, err := bw.Write(buf); err != nil {
		return err
	}
	for _, blk := range bc.keys {
		if keep != nil {
			if _, ok := keep[blk.File]; !ok {
				continue
			}
		}
		buf = buf[:0]
		if prefixDotSlash && !strings.HasPrefix(blk.File, "./") {
			buf = append(buf, "./"...)
		}
		buf = append(buf, blk.File...)
		buf = append(buf, ':')
		buf = strconv.AppendInt(buf, int64(blk.StartLine), 10)
		buf = append(buf, '.')
		buf = strconv.AppendInt(buf, int64(blk.StartCol), 10)
		buf = append(buf, ',')
		buf = strconv.AppendInt(buf, int64(blk.EndLine), 10)
		buf = append(buf, '.')
		buf = strconv.AppendInt(buf, int64(blk.EndCol), 10)
		buf = append(buf, ' ')
		buf = strconv.AppendInt(buf, int64(blk.NumStmts), 10)
		buf = append(buf, ' ')
		buf = strconv.AppendInt(buf, bc.counts[blk], 10)
		buf = append(buf, '\n')
		if _, err := bw.Write(buf); err != nil {
			return err
		}
	}
	return bw.Flush()
}
