package coverage

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"sort"
	"strings"
	"sync"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

type blockWithCount struct {
	blk   Block
	count int64
}

type aggCounts struct {
	linesTotal   int
	linesCovered int
	stmtsTotal   int
	stmtsCovered int
}

// ReportCmd merges Go coverage profiles, computes line/statement/diff coverage,
// writes merged/Cobertura/Markdown outputs, and enforces thresholds.
type ReportCmd struct {
	Profiles         []string `arg:"" help:"Coverage profile files, globs, or directories."`
	Root             string   `default:"." help:"Repository root directory." name:"root"`
	ExcludeFile      string   `help:"File containing gitignore-like exclusion patterns." name:"exclude-file"`
	Exclude          []string `help:"Inline exclusion patterns (may be repeated)." name:"exclude"`
	NoExclude        bool     `help:"Ignore all exclusion patterns." name:"no-exclude"`
	CheckCodecov     string   `help:"Fail unless this codecov.yml ignore list matches exclusion patterns." name:"check-codecov"`
	CheckGenerated   *bool    `help:"Fail if generated Go files are missing from exclusions (default: true when --exclude-file is set)." name:"check-generated"`
	Merged           string   `help:"Write merged, filtered Go coverage profile to this path." name:"merged"`
	KeepImportPaths  bool     `help:"Keep Go import paths instead of rewriting to ./relpath in --merged output." name:"keep-import-paths"`
	Cobertura        string   `help:"Write Cobertura XML report to this path." name:"cobertura"`
	Summary          string   `help:"Write Markdown coverage summary to this path." name:"summary"`
	WriteStepSummary bool     `help:"Append Markdown coverage summary to GITHUB_STEP_SUMMARY." name:"write-step-summary"`
	Top              int      `help:"Limit per-package table to the N packages with most uncovered lines (0 = all)." name:"top"`
	MinLine          *float64 `help:"Fail if total line coverage percentage is below this value." name:"min-line"`
	MinStmt          *float64 `help:"Fail if total statement coverage percentage is below this value." name:"min-stmt"`
	TargetLine       float64  `help:"Optional target line coverage percentage for displaying remaining lines needed." name:"target-line"`
	DiffBase         string   `help:"Compute new-code coverage against this git base ref (git diff <base>...HEAD)." name:"diff-base"`
	MinNewCode       *float64 `help:"Fail if new-code statement coverage percentage is below this value." name:"min-new-code"`
	Format           string   `default:"auto" enum:"auto,go,lcov" help:"Input format: auto, go, or lcov." name:"format"`
	Title            string   `default:"## Coverage" help:"Markdown heading for the coverage summary." name:"title"`
	HeaderFile       string   `help:"Optional Markdown file prepended before the summary heading." name:"header-file"`
	PackageMin       []string `help:"Per-package line coverage minimum as PATTERN=PCT (repeatable); always line coverage." name:"package-min"`
	FileMin          []string `help:"Per-file line coverage minimum as PATTERN=PCT (repeatable); always line coverage." name:"file-min"`
	Config           string   `help:"Optional .testcoverage.yml-compatible threshold config file; its thresholds gate statement coverage for Go profiles and line coverage for LCOV." name:"config"`
	Include          []string `help:"Include only files matching these glob patterns (repeatable, LCOV mode)." name:"include"`
	ShowExcluded     bool     `help:"Show excluded groups in the summary table marked (not in the total)." name:"show-excluded"`
	GroupDepth       int      `help:"Group table rows by the first N path segments (LCOV mode)." name:"group-depth"`
	Compare          []string `help:"Extra comparison column as LABEL=FILE (repeatable, LCOV mode)." name:"compare"`
	FilesUnder       *float64 `help:"List files strictly below this coverage percentage with uncovered line ranges (LCOV mode)." name:"files-under"`
}

// Run executes coverage report generation and threshold checks.
func (c *ReportCmd) Run(rt *runtime.Runtime) error {
	profilePaths, err := ExpandProfilesWithFormat(c.Profiles, c.Format)
	if err != nil {
		return err
	}
	format, err := DetectFormat(c.Format, profilePaths)
	if err != nil {
		return err
	}
	rootAbs, err := filepath.Abs(c.Root)
	if err != nil {
		return fmt.Errorf("resolve root %s: %w", c.Root, err)
	}

	thCfg, err := loadThresholdConfig(c)
	if err != nil {
		return err
	}

	pats, err := c.loadExclusionPatterns()
	if err != nil {
		return err
	}
	pats = append(pats, thCfg.excludePatterns...)
	if c.CheckCodecov != "" {
		if err := CheckCodecov(c.CheckCodecov, pats); err != nil {
			gha.ErrorAnnotation(rt.Stderr, c.CheckCodecov, err.Error())
			return &runtime.ExitError{Code: runtime.ExitFailure, Err: err, Printed: true}
		}
	}

	var excl []*regexp.Regexp
	if !c.NoExclude && len(pats) > 0 {
		excl, err = CompilePatterns(pats)
		if err != nil {
			return err
		}
	}

	if format == "lcov" {
		return c.runLCOV(rt, profilePaths, rootAbs, excl)
	}

	mods, err := DiscoverModules(rootAbs)
	if err != nil {
		return fmt.Errorf("discover go modules in %s: %w", rootAbs, err)
	}
	if len(mods) == 0 {
		return fmt.Errorf("no go.mod found under %s", rootAbs)
	}

	bc, err := readProfiles(profilePaths, mods, false)
	if err != nil {
		return err
	}

	blocksByFile := make(map[string][]blockWithCount)
	for _, blk := range bc.keys {
		blocksByFile[blk.File] = append(blocksByFile[blk.File], blockWithCount{
			blk:   blk,
			count: bc.counts[blk],
		})
	}

	checkGen := false
	if c.CheckGenerated != nil {
		checkGen = *c.CheckGenerated
	} else if c.ExcludeFile != "" && !c.NoExclude {
		checkGen = true
	}

	stats, excludedCount, missing, unlistedGen, err := collectFileStats(blocksByFile, rootAbs, excl, c.NoExclude, checkGen)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		limit := min(5, len(missing))
		return fmt.Errorf("profile references files missing from checkout: %v", missing[:limit])
	}

	if c.Merged != "" {
		if err := c.writeMerged(c.Merged, bc, stats, mods); err != nil {
			return err
		}
	}

	var diffSum *DiffSummary
	if c.DiffBase != "" {
		diffSum, err = computeDiffCoverage(rt.Ctx, rootAbs, c.DiffBase, blocksByFile, stats)
		if err != nil {
			return err
		}
	}

	total := aggregateTotal(stats)
	linePct := pct(total.linesCovered, total.linesTotal)
	stmtPct := pct(total.stmtsCovered, total.stmtsTotal)
	md := buildSummaryMarkdown(total, excludedCount, unlistedGen, diffSum, stats, c)
	if c.HeaderFile != "" {
		hdr, hErr := os.ReadFile(c.HeaderFile)
		if hErr != nil {
			return fmt.Errorf("read --header-file %s: %w", c.HeaderFile, hErr)
		}
		prefix := string(hdr)
		if len(prefix) > 0 && !strings.HasSuffix(prefix, "\n") {
			prefix += "\n"
		}
		md = prefix + "\n" + md
	}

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

	if c.Cobertura != "" {
		if err := writeCoberturaFile(c.Cobertura, stats, total.linesCovered, total.linesTotal); err != nil {
			return err
		}
	}

	passed := true
	var failMsgs []string
	if len(unlistedGen) > 0 {
		passed = false
		msg := fmt.Sprintf("generated files missing from exclusions: %v", unlistedGen)
		gha.ErrorAnnotation(rt.Stderr, "", msg)
		failMsgs = append(failMsgs, msg)
	}
	if c.MinLine != nil && linePct < *c.MinLine {
		passed = false
		msg := fmt.Sprintf("total line coverage %.2f%% is below minimum %.2f%%", linePct, *c.MinLine)
		gha.ErrorAnnotation(rt.Stderr, "", msg)
		failMsgs = append(failMsgs, msg)
	}
	minStmt := c.MinStmt
	if minStmt == nil {
		minStmt = thCfg.total
	}
	if minStmt != nil && stmtPct < *minStmt {
		passed = false
		msg := fmt.Sprintf("total statement coverage %.2f%% is below minimum %.2f%%", stmtPct, *minStmt)
		gha.ErrorAnnotation(rt.Stderr, "", msg)
		failMsgs = append(failMsgs, msg)
	}
	if c.MinNewCode != nil && diffSum != nil && diffSum.StmtsTotal > 0 {
		newPct := pct(diffSum.StmtsCovered, diffSum.StmtsTotal)
		if newPct < *c.MinNewCode {
			passed = false
			msg := fmt.Sprintf("new code statement coverage %.2f%% is below minimum %.2f%%", newPct, *c.MinNewCode)
			gha.ErrorAnnotation(rt.Stderr, "", msg)
			failMsgs = append(failMsgs, msg)
		}
	}
	byPkg := aggregateByPackage(stats)
	byFile := make(map[string]aggCounts, len(stats))
	for file, fs := range stats {
		agg := aggCounts{linesTotal: len(fs.hits), stmtsTotal: fs.stmtsTotal, stmtsCovered: fs.stmtsCovered}
		for _, hits := range fs.hits {
			if hits > 0 {
				agg.linesCovered++
			}
		}
		byFile[file] = agg
	}
	for _, msg := range thCfg.check(byPkg, byFile, mods, true) {
		passed = false
		gha.ErrorAnnotation(rt.Stderr, "", msg)
		failMsgs = append(failMsgs, msg)
	}

	newCodeStr := "N/A"
	if diffSum != nil && diffSum.StmtsTotal > 0 {
		newCodeStr = fmt.Sprintf("%.2f", pct(diffSum.StmtsCovered, diffSum.StmtsTotal))
	}
	passedStr := "true"
	if !passed {
		passedStr = "false"
	}
	if err := gha.WriteOutputs(rt.OutputPath(), map[string]string{
		"line-coverage":     fmt.Sprintf("%.2f", linePct),
		"stmt-coverage":     fmt.Sprintf("%.2f", stmtPct),
		"new-code-coverage": newCodeStr,
		"lines-covered":     fmt.Sprintf("%d", total.linesCovered),
		"lines-total":       fmt.Sprintf("%d", total.linesTotal),
		"stmts-covered":     fmt.Sprintf("%d", total.stmtsCovered),
		"stmts-total":       fmt.Sprintf("%d", total.stmtsTotal),
		"passed":            passedStr,
	}); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(rt.Stdout, "TOTAL_LINE_COVERAGE=%.2f\nTOTAL_STMT_COVERAGE=%.2f\n", linePct, stmtPct)
	if !passed {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(strings.Join(failMsgs, "; ")), Printed: true}
	}
	return nil
}

func (c *ReportCmd) loadExclusionPatterns() ([]string, error) {
	var pats []string
	if c.ExcludeFile != "" {
		loaded, err := LoadPatterns(c.ExcludeFile)
		if err != nil {
			return nil, err
		}
		pats = append(pats, loaded...)
	}
	for _, p := range c.Exclude {
		p = strings.TrimSpace(p)
		if p != "" {
			pats = append(pats, p)
		}
	}
	return pats, nil
}

func (c *ReportCmd) writeMerged(outPath string, bc *blockCounts, stats map[string]*fileStat, mods map[string]string) error {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("create dir for %s: %w", outPath, err)
	}
	f, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("create %s: %w", outPath, err)
	}
	defer f.Close()

	keep := make(map[string]struct{}, len(stats))
	for file := range stats {
		keep[file] = struct{}{}
	}
	if !c.KeepImportPaths {
		return writeMergedProfile(f, bc.mode, bc, true, keep)
	}

	// Re-map repo-relative paths back to import paths using longest matching module dir.
	outBC := &blockCounts{counts: make(map[Block]int64, len(bc.keys)), mode: bc.mode}
	for _, blk := range bc.keys {
		if _, ok := keep[blk.File]; !ok {
			continue
		}
		mapped := blk
		mapped.File = toImportPath(blk.File, mods)
		outBC.keys = append(outBC.keys, mapped)
		outBC.counts[mapped] = bc.counts[blk]
	}
	return writeMergedProfile(f, bc.mode, outBC, false, nil)
}

func toImportPath(rel string, mods map[string]string) string {
	bestDir := ""
	bestMod := ""
	found := false
	for mp, dir := range mods {
		if dir == "." || dir == "" {
			if !found {
				bestDir = ""
				bestMod = mp
				found = true
			}
			continue
		}
		if rel == dir || strings.HasPrefix(rel, dir+"/") {
			if !found || len(dir) > len(bestDir) {
				bestDir = dir
				bestMod = mp
				found = true
			}
		}
	}
	if !found {
		return rel
	}
	if bestDir == "" {
		return bestMod + "/" + rel
	}
	return bestMod + strings.TrimPrefix(rel, bestDir)
}

func collectFileStats(
	blocksByFile map[string][]blockWithCount,
	root string,
	excl []*regexp.Regexp,
	noExclude, checkGenerated bool,
) (map[string]*fileStat, int, []string, []string, error) {
	files := make([]string, 0, len(blocksByFile))
	for f := range blocksByFile {
		files = append(files, f)
	}
	sort.Strings(files)

	excludedCount := 0
	work := make([]string, 0, len(files))
	for _, rel := range files {
		if matchesAny(excl, rel) {
			excludedCount++
			continue
		}
		work = append(work, rel)
	}

	type fileResult struct {
		stat    *fileStat
		missing bool
		isGen   bool
		err     error
	}
	results := make([]fileResult, len(work))
	checkGen := checkGenerated && !noExclude
	processOne := func(i int) {
		rel := work[i]
		full := filepath.Join(root, filepath.FromSlash(rel))
		code, isGen, err := scanGoFile(full, checkGen)
		if errors.Is(err, os.ErrNotExist) {
			results[i] = fileResult{missing: true}
			return
		}
		if err != nil {
			results[i] = fileResult{err: fmt.Errorf("scan code lines in %s: %w", rel, err)}
			return
		}
		blocks := blocksByFile[rel]
		fs := &fileStat{hits: make(map[int]int64, min(len(code.dense), max(1, len(blocks)*4)))}
		for _, bc := range blocks {
			fs.stmtsTotal += bc.blk.NumStmts
			if bc.count > 0 {
				fs.stmtsCovered += bc.blk.NumStmts
			}
			end := min(bc.blk.EndLine, code.last)
			start := max(1, bc.blk.StartLine)
			for ln := start; ln <= end; ln++ {
				if code.has(ln) {
					fs.hits[ln] += bc.count
				}
			}
		}
		results[i] = fileResult{stat: fs, isGen: isGen}
	}

	if len(work) <= 1 {
		for i := range work {
			processOne(i)
		}
	} else {
		workers := min(len(work), max(1, goruntime.GOMAXPROCS(0)))
		jobs := make(chan int, len(work))
		var wg sync.WaitGroup
		wg.Add(workers)
		for range workers {
			go func() {
				defer wg.Done()
				for i := range jobs {
					processOne(i)
				}
			}()
		}
		for i := range work {
			jobs <- i
		}
		close(jobs)
		wg.Wait()
	}

	stats := make(map[string]*fileStat, len(work))
	var missing, unlistedGen []string
	for i, rel := range work {
		r := results[i]
		if r.err != nil {
			return nil, 0, nil, nil, r.err
		}
		if r.isGen {
			unlistedGen = append(unlistedGen, rel)
		}
		if r.missing {
			missing = append(missing, rel)
			continue
		}
		stats[rel] = r.stat
	}
	return stats, excludedCount, missing, unlistedGen, nil
}

func matchesAny(res []*regexp.Regexp, s string) bool {
	for _, re := range res {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

func aggregateTotal(stats map[string]*fileStat) aggCounts {
	var total aggCounts
	for _, fs := range stats {
		total.linesTotal += len(fs.hits)
		for _, hits := range fs.hits {
			if hits > 0 {
				total.linesCovered++
			}
		}
		total.stmtsTotal += fs.stmtsTotal
		total.stmtsCovered += fs.stmtsCovered
	}
	return total
}

func aggregateByPackage(stats map[string]*fileStat) map[string]aggCounts {
	byPkg := make(map[string]aggCounts)
	for file, fs := range stats {
		pkg := path.Dir(file)
		if pkg == "" {
			pkg = "."
		}
		agg := byPkg[pkg]
		agg.linesTotal += len(fs.hits)
		for _, hits := range fs.hits {
			if hits > 0 {
				agg.linesCovered++
			}
		}
		agg.stmtsTotal += fs.stmtsTotal
		agg.stmtsCovered += fs.stmtsCovered
		byPkg[pkg] = agg
	}
	return byPkg
}

func buildSummaryMarkdown(
	total aggCounts,
	excludedCount int,
	unlistedGen []string,
	diffSum *DiffSummary,
	stats map[string]*fileStat,
	c *ReportCmd,
) string {
	linePct := pct(total.linesCovered, total.linesTotal)
	stmtPct := pct(total.stmtsCovered, total.stmtsTotal)

	var b strings.Builder
	heading := c.Title
	if heading == "" {
		heading = "## Coverage"
	}
	b.WriteString(heading + "\n\n")
	exclNote := ""
	if !c.NoExclude && excludedCount > 0 {
		if c.ExcludeFile != "" {
			exclNote = fmt.Sprintf(" | %d files excluded (see `%s`)", excludedCount, c.ExcludeFile)
		} else {
			exclNote = fmt.Sprintf(" | %d files excluded", excludedCount)
		}
	}
	_, _ = fmt.Fprintf(
		&b,
		"**Total line coverage: %.2f%%** (%d of %d lines) | statement coverage: %.2f%% (%d of %d)%s\n\n",
		linePct, total.linesCovered, total.linesTotal, stmtPct, total.stmtsCovered, total.stmtsTotal, exclNote,
	)

	if c.TargetLine > 0 && total.linesTotal > 0 {
		need := int(math.Ceil(c.TargetLine*float64(total.linesTotal)/100.0)) - total.linesCovered
		if need < 0 {
			need = 0
		}
		_, _ = fmt.Fprintf(&b, "Covered lines still needed for %.1f%%: **%d**\n\n", c.TargetLine, need)
	}

	if diffSum != nil {
		newPctStr := "N/A"
		if diffSum.StmtsTotal > 0 {
			newPctStr = fmt.Sprintf("%.2f%%", pct(diffSum.StmtsCovered, diffSum.StmtsTotal))
		}
		_, _ = fmt.Fprintf(
			&b,
			"### New code coverage (vs `%s`)\n\n**%s** (%d of %d statements | %d of %d lines)\n\n",
			diffSum.Base, newPctStr, diffSum.StmtsCovered, diffSum.StmtsTotal, diffSum.LinesCovered, diffSum.LinesTotal,
		)
		if len(diffSum.Files) > 0 {
			b.WriteString("| File | Stmt % | Stmts | Line % | Lines |\n|---|---:|---:|---:|---:|\n")
			for _, f := range diffSum.Files {
				_, _ = fmt.Fprintf(
					&b,
					"| `%s` | %.1f | %d/%d | %.1f | %d/%d |\n",
					f.File,
					pct(f.StmtsCovered, f.StmtsTotal), f.StmtsCovered, f.StmtsTotal,
					pct(f.LinesCovered, f.LinesTotal), f.LinesCovered, f.LinesTotal,
				)
			}
			b.WriteString("\n")
		}
	}

	byPkg := aggregateByPackage(stats)
	type pkgRow struct {
		name string
		agg  aggCounts
	}
	rows := make([]pkgRow, 0, len(byPkg))
	for name, agg := range byPkg {
		rows = append(rows, pkgRow{name: name, agg: agg})
	}
	sort.Slice(rows, func(i, j int) bool {
		ui := rows[i].agg.linesTotal - rows[i].agg.linesCovered
		uj := rows[j].agg.linesTotal - rows[j].agg.linesCovered
		if ui != uj {
			return ui > uj
		}
		return rows[i].name < rows[j].name
	})
	if c.Top > 0 && len(rows) > c.Top {
		rows = rows[:c.Top]
	}

	title := "Per package"
	if c.Top > 0 {
		title = fmt.Sprintf("Per package (top %d by uncovered lines)", c.Top)
	}
	_, _ = fmt.Fprintf(&b, "### %s\n\n| Package | lines | covered | line %% | uncovered | stmt %% |\n|---|---:|---:|---:|---:|---:|\n", title)
	for _, r := range rows {
		_, _ = fmt.Fprintf(
			&b,
			"| `%s` | %d | %d | %.1f | %d | %.1f |\n",
			r.name, r.agg.linesTotal, r.agg.linesCovered,
			pct(r.agg.linesCovered, r.agg.linesTotal),
			r.agg.linesTotal-r.agg.linesCovered,
			pct(r.agg.stmtsCovered, r.agg.stmtsTotal),
		)
	}
	if len(unlistedGen) > 0 {
		quoted := make([]string, len(unlistedGen))
		for i, g := range unlistedGen {
			quoted[i] = "`" + g + "`"
		}
		_, _ = fmt.Fprintf(&b, "\n**Generated files not in the exclusion list:** %s\n", strings.Join(quoted, ", "))
	}
	return b.String()
}

func pct(covered, total int) float64 {
	if total == 0 {
		return 100.0
	}
	return 100.0 * float64(covered) / float64(total)
}

func writeTextFile(outPath, content string) error {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("create dir for %s: %w", outPath, err)
	}
	if err := os.WriteFile(outPath, []byte(content), 0o600); err != nil {
		return fmt.Errorf("write %s: %w", outPath, err)
	}
	return nil
}

func writeCoberturaFile(outPath string, stats map[string]*fileStat, linesCovered, linesTotal int) error {
	if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
		return fmt.Errorf("create dir for %s: %w", outPath, err)
	}
	f, err := os.Create(outPath)
	if err != nil {
		return fmt.Errorf("create %s: %w", outPath, err)
	}
	defer f.Close()
	return WriteCobertura(f, stats, linesCovered, linesTotal)
}
