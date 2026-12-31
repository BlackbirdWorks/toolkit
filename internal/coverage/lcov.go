package coverage

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/bits"
	"os"
	"path"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// DetectFormat determines whether profile inputs are Go cover profiles or LCOV tracefiles.
func DetectFormat(requested string, paths []string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(requested)) {
	case "go":
		return "go", nil
	case "lcov":
		return "lcov", nil
	case "", "auto":
	default:
		return "", fmt.Errorf("unknown coverage format %q (allowed: auto, go, lcov)", requested)
	}

	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			_ = f.Close()
			if strings.HasPrefix(line, "mode:") {
				return "go", nil
			}
			if strings.HasPrefix(line, "SF:") ||
				strings.HasPrefix(line, "TN:") ||
				strings.HasPrefix(line, "DA:") ||
				line == "end_of_record" {
				return "lcov", nil
			}
			break
		}
		_ = f.Close()
		ext := strings.ToLower(filepath.Ext(p))
		if ext == ".info" || ext == ".lcov" {
			return "lcov", nil
		}
	}
	return "go", nil
}

// ExpandProfilesWithFormat resolves files, globs, and directories (up to depth 2)
// for the requested coverage format ("auto", "go", or "lcov").
func ExpandProfilesWithFormat(inputs []string, format string) ([]string, error) {
	if len(inputs) == 0 {
		return nil, errNoInputs
	}
	exts := []string{".out"}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "lcov":
		exts = []string{".info", ".lcov"}
	case "", "auto":
		exts = []string{".out", ".info", ".lcov"}
	}
	hasExt := func(name string) bool {
		for _, ext := range exts {
			if strings.HasSuffix(name, ext) {
				return true
			}
		}
		return false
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
				if depth <= 2 && hasExt(d.Name()) {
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

// ReadLCOVFiles parses one or more LCOV files and combines duplicate SF/DA records by summing hits.
// Other LCOV records (TN, FN, FNDA, BRDA, etc.) are tolerated and ignored.
func ReadLCOVFiles(paths []string) (map[string]map[int]uint64, error) {
	if len(paths) <= 1 {
		files := make(map[string]map[int]uint64)
		for _, p := range paths {
			if err := parseOneLCOV(p, files); err != nil {
				return nil, err
			}
		}
		return files, nil
	}
	type result struct {
		idx   int
		files map[string]map[int]uint64
		err   error
	}
	workers := min(len(paths), max(1, goruntime.GOMAXPROCS(0)))
	jobs := make(chan int, len(paths))
	done := make(chan result, workers)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for i := range jobs {
				local := make(map[string]map[int]uint64)
				err := parseOneLCOV(paths[i], local)
				done <- result{idx: i, files: local, err: err}
			}
		}()
	}
	for i := range paths {
		jobs <- i
	}
	close(jobs)
	go func() {
		wg.Wait()
		close(done)
	}()

	merged := make(map[string]map[int]uint64)
	var firstErr error
	firstErrIdx := len(paths)
	for r := range done {
		if r.err != nil {
			if r.idx < firstErrIdx {
				firstErrIdx = r.idx
				firstErr = r.err
			}
			continue
		}
		for sf, lines := range r.files {
			dst := merged[sf]
			if dst == nil {
				merged[sf] = lines
				continue
			}
			for ln, hits := range lines {
				dst[ln] = addHits(dst[ln], hits)
			}
		}
	}
	if firstErr != nil {
		return nil, firstErr
	}
	return merged, nil
}

func parseASCIIUintDigits(b []byte) (uint64, bool) {
	if len(b) == 0 {
		return 0, false
	}
	var v uint64
	for _, c := range b {
		if c < '0' || c > '9' {
			return 0, false
		}
		d := uint64(c - '0')
		if v > (math.MaxUint64-d)/10 {
			return 0, false
		}
		v = v*10 + d
	}
	return v, true
}

func parseASCIIUint(b []byte) (uint64, bool) {
	return parseASCIIUintDigits(bytes.TrimSpace(b))
}

func parseASCIILineNum(b []byte) (int, bool) {
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return 0, false
	}
	neg := false
	switch b[0] {
	case '+':
		b = b[1:]
	case '-':
		neg = true
		b = b[1:]
	}
	v, ok := parseASCIIUintDigits(b)
	if !ok || v > math.MaxInt {
		return 0, false
	}
	if neg && v != 0 {
		return 0, false
	}
	return int(v), true
}

func parseOneLCOV(p string, files map[string]map[int]uint64) error {
	lcovEndRecord := []byte("end_of_record")
	lcovTagSF := []byte("SF")
	lcovTagDA := []byte("DA")

	f, err := os.Open(p)
	if err != nil {
		return fmt.Errorf("open lcov %s: %w", p, err)
	}
	defer f.Close()

	var current map[int]uint64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for sc.Scan() {
		lineNo++
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if bytes.Equal(line, lcovEndRecord) {
			current = nil
			continue
		}
		tag, value, ok := bytes.Cut(line, []byte(":"))
		if !ok {
			continue
		}
		switch {
		case bytes.Equal(tag, lcovTagSF):
			sf := string(bytes.TrimSpace(value))
			if sf == "" {
				current = nil
				continue
			}
			if files[sf] == nil {
				files[sf] = make(map[int]uint64)
			}
			current = files[sf]
		case bytes.Equal(tag, lcovTagDA):
			if current == nil {
				continue
			}
			lnBytes, rest, ok := bytes.Cut(value, []byte(","))
			if !ok {
				return fmt.Errorf("parse lcov %s:%d: invalid DA record %q", p, lineNo, string(line))
			}
			hitsBytes, _, _ := bytes.Cut(rest, []byte(","))
			ln, okLn := parseASCIILineNum(lnBytes)
			hits, okHits := parseASCIIUint(hitsBytes)
			if !okLn || !okHits {
				return fmt.Errorf("parse lcov %s:%d: invalid DA values %q", p, lineNo, string(line))
			}
			current[ln] = addHits(current[ln], hits)
		}
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("read lcov %s: %w", p, err)
	}
	return nil
}

// addHits adds two execution counts, stopping at the largest uint64 instead of
// wrapping: LLVM can already emit that value for a saturated counter.
func addHits(a, b uint64) uint64 {
	sum, carry := bits.Add64(a, b, 0)
	if carry != 0 {
		return math.MaxUint64
	}
	return sum
}

// WriteLCOV writes merged LCOV line coverage records in deterministic order.
func WriteLCOV(w io.Writer, files map[string]map[int]uint64) error {
	bw := bufio.NewWriter(w)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)

	buf := make([]byte, 0, 128)
	var nums []int
	for _, name := range names {
		lines := files[name]
		if len(lines) == 0 {
			continue
		}
		buf = buf[:0]
		buf = append(buf, "SF:"...)
		buf = append(buf, name...)
		buf = append(buf, '\n')
		if _, err := bw.Write(buf); err != nil {
			return err
		}
		nums = nums[:0]
		for ln := range lines {
			nums = append(nums, ln)
		}
		sort.Ints(nums)
		covered := 0
		for _, ln := range nums {
			hits := lines[ln]
			if hits > 0 {
				covered++
			}
			buf = buf[:0]
			buf = append(buf, "DA:"...)
			buf = strconv.AppendInt(buf, int64(ln), 10)
			buf = append(buf, ',')
			buf = strconv.AppendUint(buf, hits, 10)
			buf = append(buf, '\n')
			if _, err := bw.Write(buf); err != nil {
				return err
			}
		}
		buf = buf[:0]
		buf = append(buf, "LF:"...)
		buf = strconv.AppendInt(buf, int64(len(nums)), 10)
		buf = append(buf, "\nLH:"...)
		buf = strconv.AppendInt(buf, int64(covered), 10)
		buf = append(buf, "\nend_of_record\n"...)
		if _, err := bw.Write(buf); err != nil {
			return err
		}
	}
	return bw.Flush()
}

// NormalizeLCOV normalizes LCOV SF paths relative to rootAbs (or earliest suffix matching includeRes)
// and filters to paths matching includeRes when non-empty.
func NormalizeLCOV(
	raw map[string]map[int]uint64,
	rootAbs string,
	includeRes []*regexp.Regexp,
) map[string]map[int]uint64 {
	rootSlash := ""
	if rootAbs != "" {
		rootSlash = strings.TrimRight(filepath.ToSlash(filepath.Clean(rootAbs)), "/") + "/"
	}
	out := make(map[string]map[int]uint64, len(raw))
	for sf, lines := range raw {
		norm := normalizeLCOVPath(sf, rootSlash, includeRes)
		if norm == "" {
			continue
		}
		if out[norm] == nil {
			out[norm] = make(map[int]uint64, len(lines))
		}
		for ln, hits := range lines {
			out[norm][ln] = addHits(out[norm][ln], hits)
		}
	}
	return out
}

func normalizeLCOVPath(sf, rootSlash string, includeRes []*regexp.Regexp) string {
	s := strings.ReplaceAll(strings.TrimSpace(sf), "\\", "/")
	rel := s
	if rootSlash != "" && strings.HasPrefix(s, rootSlash) {
		rel = strings.TrimPrefix(s, rootSlash)
	}
	rel = path.Clean(strings.TrimPrefix(rel, "./"))

	if len(includeRes) == 0 {
		return strings.TrimPrefix(rel, "/")
	}

	if matchesAny(includeRes, rel) {
		return strings.TrimPrefix(rel, "/")
	}
	// Handle LCOV files recorded under a different checkout directory prefix.
	cand := s
	for {
		idx := strings.IndexByte(cand, '/')
		if idx < 0 {
			return ""
		}
		cand = cand[idx+1:]
		if cand == "" {
			return ""
		}
		if matchesAny(includeRes, cand) {
			return cand
		}
	}
}

// FormatUncoveredRanges renders uncovered executable lines as compact ranges.
// Non-executable gaps between uncovered lines do not split a range.
func FormatUncoveredRanges(lines map[int]uint64) string {
	nums := make([]int, 0, len(lines))
	for ln := range lines {
		nums = append(nums, ln)
	}
	sort.Ints(nums)

	var parts []string
	start := -1
	last := -1
	flush := func() {
		if start < 0 {
			return
		}
		if start == last {
			parts = append(parts, strconv.Itoa(start))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", start, last))
		}
		start = -1
	}
	for _, ln := range nums {
		if lines[ln] == 0 {
			if start < 0 {
				start = ln
			}
			last = ln
		} else {
			flush()
		}
	}
	flush()
	return strings.Join(parts, ", ")
}

func formatCutPct(covered, total int) string {
	if total == 0 {
		return "-"
	}
	tenths := (int64(covered) * 1000) / int64(total)
	return fmt.Sprintf("%d.%d%%", tenths/10, tenths%10)
}

func groupKeyForPath(filePath string, depth int) string {
	clean := path.Clean(strings.TrimPrefix(filePath, "./"))
	if depth <= 0 {
		dir := path.Dir(clean)
		if dir == "" || dir == "." {
			return "."
		}
		return dir
	}
	segs := strings.Split(clean, "/")
	if len(segs) <= depth {
		dir := path.Dir(clean)
		if dir == "" || dir == "." {
			return "."
		}
		return dir
	}
	return strings.Join(segs[:depth], "/")
}

type compareReport struct {
	label string
	files map[string]map[int]uint64
}

func (c *ReportCmd) runLCOV(rt *runtime.Runtime, profilePaths []string, rootAbs string, excl []*regexp.Regexp) error {
	var inclRes []*regexp.Regexp
	var err error
	if len(c.Include) > 0 {
		inclRes, err = CompilePatterns(c.Include)
		if err != nil {
			return err
		}
	}

	raw, err := ReadLCOVFiles(profilePaths)
	if err != nil {
		return err
	}
	files := NormalizeLCOV(raw, rootAbs, inclRes)

	var compares []compareReport
	for _, spec := range c.Compare {
		label, filePath, ok := strings.Cut(spec, "=")
		if !ok || strings.TrimSpace(label) == "" || strings.TrimSpace(filePath) == "" {
			return &runtime.ExitError{
				Code: runtime.ExitUsage,
				Err:  fmt.Errorf("invalid --compare %q (want LABEL=FILE)", spec),
			}
		}
		cRaw, cErr := ReadLCOVFiles([]string{strings.TrimSpace(filePath)})
		if cErr != nil {
			return cErr
		}
		compares = append(compares, compareReport{
			label: strings.TrimSpace(label),
			files: NormalizeLCOV(cRaw, rootAbs, inclRes),
		})
	}

	includedFiles := make(map[string]map[int]uint64)
	allFiles := make(map[string]map[int]uint64)
	excludedGroups := make(map[string]bool)
	for f, lines := range files {
		if len(lines) == 0 {
			continue
		}
		allFiles[f] = lines
		if !c.NoExclude && matchesAny(excl, f) {
			excludedGroups[groupKeyForPath(f, c.GroupDepth)] = true
			continue
		}
		includedFiles[f] = lines
	}
	// If any file in a group is included, the group itself is not wholly excluded.
	for f := range includedFiles {
		delete(excludedGroups, groupKeyForPath(f, c.GroupDepth))
	}

	totalCov, totalLines := sumLCOV(includedFiles)
	if totalLines == 0 {
		return errNoCoverageData
	}
	linePct := pct(totalCov, totalLines)

	title := c.Title
	if title == "" {
		title = "## Coverage"
	}
	var b strings.Builder
	if c.HeaderFile != "" {
		hdr, hErr := os.ReadFile(c.HeaderFile)
		if hErr != nil {
			return fmt.Errorf("read --header-file %s: %w", c.HeaderFile, hErr)
		}
		b.Write(hdr)
		if len(hdr) > 0 && hdr[len(hdr)-1] != '\n' {
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
	}
	b.WriteString(title + "\n\n")
	b.WriteString("| Group | Lines | Covered |")
	for _, cmp := range compares {
		_, _ = fmt.Fprintf(&b, " %s |", cmp.label)
	}
	b.WriteString("\n|---|---:|---:|")
	for range compares {
		b.WriteString("---:|")
	}
	b.WriteByte('\n')

	groupSource := includedFiles
	if c.ShowExcluded {
		groupSource = allFiles
	}
	groupFiles := make(map[string]map[string]map[int]uint64)
	for f, lines := range groupSource {
		gk := groupKeyForPath(f, c.GroupDepth)
		if groupFiles[gk] == nil {
			groupFiles[gk] = make(map[string]map[int]uint64)
		}
		groupFiles[gk][f] = lines
	}
	groupNames := make([]string, 0, len(groupFiles))
	for g := range groupFiles {
		groupNames = append(groupNames, g)
	}
	sort.Strings(groupNames)

	for _, g := range groupNames {
		gc, gt := sumLCOV(groupFiles[g])
		label := fmt.Sprintf("`%s`", g)
		if excludedGroups[g] {
			label = fmt.Sprintf("`%s` (not in the total)", g)
		}
		_, _ = fmt.Fprintf(&b, "| %s | %d | %s |", label, gt, formatCutPct(gc, gt))
		for _, cmp := range compares {
			cc, ct := sumLCOVGroup(cmp.files, g, c.GroupDepth)
			_, _ = fmt.Fprintf(&b, " %s |", formatCutPct(cc, ct))
		}
		b.WriteByte('\n')
	}

	_, _ = fmt.Fprintf(&b, "| **total** | %d | %s |", totalLines, formatCutPct(totalCov, totalLines))
	for _, cmp := range compares {
		cc, ct := sumLCOVFiltered(cmp.files, excl, c.NoExclude)
		_, _ = fmt.Fprintf(&b, " %s |", formatCutPct(cc, ct))
	}
	b.WriteByte('\n')

	if c.FilesUnder != nil {
		b.WriteString(formatFilesUnderSection(includedFiles, *c.FilesUnder))
	}
	md := b.String()

	if c.Summary != "" {
		if err := writeTextFile(c.Summary, md); err != nil {
			return err
		}
	}
	if c.WriteStepSummary {
		if err := gha.AppendSummary(rt.SummaryPath(), md); err != nil {
			return err
		}
	}
	_, _ = fmt.Fprint(rt.Stdout, md)

	if c.Merged != "" {
		if err := os.MkdirAll(filepath.Dir(c.Merged), 0o755); err != nil {
			return fmt.Errorf("create dir for %s: %w", c.Merged, err)
		}
		outF, err := os.Create(c.Merged)
		if err != nil {
			return fmt.Errorf("create %s: %w", c.Merged, err)
		}
		writeErr := WriteLCOV(outF, includedFiles)
		closeErr := outF.Close()
		if writeErr != nil {
			return writeErr
		}
		if closeErr != nil {
			return closeErr
		}
	}

	thCfg, err := loadThresholdConfig(c)
	if err != nil {
		return err
	}

	passed := true
	var failMsgs []string
	minLine := c.MinLine
	if minLine == nil && thCfg.total != nil {
		minLine = thCfg.total
	}
	if minLine != nil && linePct < *minLine {
		passed = false
		msg := fmt.Sprintf("total line coverage %.2f%% is below minimum %.2f%%", linePct, *minLine)
		gha.ErrorAnnotation(rt.Stderr, "", msg)
		failMsgs = append(failMsgs, msg)
	}

	groupAgg := make(map[string]aggCounts, len(groupNames))
	for _, g := range groupNames {
		if excludedGroups[g] {
			continue
		}
		gc, gt := sumLCOV(groupFiles[g])
		groupAgg[g] = aggCounts{linesCovered: gc, linesTotal: gt}
	}
	fileAgg := make(map[string]aggCounts, len(includedFiles))
	for f, lines := range includedFiles {
		fc, ft := sumLCOV(map[string]map[int]uint64{f: lines})
		fileAgg[f] = aggCounts{linesCovered: fc, linesTotal: ft}
	}
	for _, msg := range thCfg.check(groupAgg, fileAgg, nil, false) {
		passed = false
		gha.ErrorAnnotation(rt.Stderr, "", msg)
		failMsgs = append(failMsgs, msg)
	}

	passedStr := "true"
	if !passed {
		passedStr = "false"
	}
	if err := gha.WriteOutputs(rt.OutputPath(), map[string]string{
		"line-coverage": fmt.Sprintf("%.2f", linePct),
		"lines-covered": fmt.Sprintf("%d", totalCov),
		"lines-total":   fmt.Sprintf("%d", totalLines),
		"passed":        passedStr,
	}); err != nil {
		return err
	}

	if !passed {
		return &runtime.ExitError{
			Code:    runtime.ExitFailure,
			Err:     fmt.Errorf("%s", strings.Join(failMsgs, "; ")),
			Printed: true,
		}
	}
	return nil
}

func formatFilesUnderSection(files map[string]map[int]uint64, floor float64) string {
	type lowRow struct {
		file    string
		covered int
		total   int
		pctVal  float64
	}
	var low []lowRow
	for f, lines := range files {
		fc, ft := sumLCOV(map[string]map[int]uint64{f: lines})
		if ft == 0 {
			continue
		}
		p := pct(fc, ft)
		if p < floor {
			low = append(low, lowRow{file: f, covered: fc, total: ft, pctVal: p})
		}
	}
	sort.Slice(low, func(i, j int) bool {
		if low[i].pctVal != low[j].pctVal {
			return low[i].pctVal < low[j].pctVal
		}
		return low[i].file < low[j].file
	})

	var b strings.Builder
	_, _ = fmt.Fprintf(&b, "\n### Files under %g%%\n\n", floor)
	if len(low) == 0 {
		b.WriteString("None.\n")
		return b.String()
	}
	b.WriteString("| File | Lines | Covered | Uncovered lines |\n|---|---:|---:|---|\n")
	for _, r := range low {
		_, _ = fmt.Fprintf(
			&b,
			"| `%s` | %d | %s | %s |\n",
			r.file, r.total, formatCutPct(r.covered, r.total), FormatUncoveredRanges(files[r.file]),
		)
	}
	return b.String()
}

func sumLCOV(files map[string]map[int]uint64) (covered, total int) {
	for _, lines := range files {
		for _, hits := range lines {
			total++
			if hits > 0 {
				covered++
			}
		}
	}
	return covered, total
}

func sumLCOVGroup(files map[string]map[int]uint64, group string, depth int) (covered, total int) {
	for f, lines := range files {
		if groupKeyForPath(f, depth) != group {
			continue
		}
		for _, hits := range lines {
			total++
			if hits > 0 {
				covered++
			}
		}
	}
	return covered, total
}

func sumLCOVFiltered(files map[string]map[int]uint64, excl []*regexp.Regexp, noExclude bool) (covered, total int) {
	for f, lines := range files {
		if !noExclude && matchesAny(excl, f) {
			continue
		}
		for _, hits := range lines {
			total++
			if hits > 0 {
				covered++
			}
		}
	}
	return covered, total
}
