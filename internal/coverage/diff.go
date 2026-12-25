package coverage

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/proc"
)

var hunkHeaderRe = regexp.MustCompile(`^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@`)

// DiffFileStat stores new-code statement and line coverage for a single changed file.
type DiffFileStat struct {
	File         string
	StmtsCovered int
	StmtsTotal   int
	LinesCovered int
	LinesTotal   int
}

// DiffSummary holds aggregated new-code coverage metrics across changed files.
type DiffSummary struct {
	Base         string
	Files        []DiffFileStat
	StmtsCovered int
	StmtsTotal   int
	LinesCovered int
	LinesTotal   int
}

// ParseUnifiedDiff extracts added/modified line numbers in the new version of each file
// from a `git diff -U0` output.
func ParseUnifiedDiff(diff []byte) map[string]map[int]struct{} {
	changed := make(map[string]map[int]struct{})
	var currentFile string

	sc := bufio.NewScanner(bytes.NewReader(diff))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if rest, ok := strings.CutPrefix(line, "+++ b/"); ok {
			currentFile = strings.TrimSpace(rest)
			if _, exists := changed[currentFile]; !exists {
				changed[currentFile] = make(map[int]struct{})
			}
			continue
		}
		if strings.HasPrefix(line, "+++ /dev/null") {
			currentFile = ""
			continue
		}
		if currentFile == "" || !strings.HasPrefix(line, "@@ ") {
			continue
		}
		m := hunkHeaderRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		start, _ := strconv.Atoi(m[1])
		count := 1
		if m[2] != "" {
			count, _ = strconv.Atoi(m[2])
		}
		if count <= 0 {
			continue
		}
		fileLines := changed[currentFile]
		for ln := start; ln < start+count; ln++ {
			fileLines[ln] = struct{}{}
		}
	}
	return changed
}

func computeDiffCoverage(
	ctx context.Context,
	root, base string,
	blocksByFile map[string][]blockWithCount,
	stats map[string]*fileStat,
) (*DiffSummary, error) {
	cmd := proc.Command(ctx, "git", "-C", root, "diff", base+"...HEAD", "-U0")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff %s...HEAD: %w", base, err)
	}
	changed := ParseUnifiedDiff(out)
	return summarizeDiff(base, changed, blocksByFile, stats), nil
}

func summarizeDiff(
	base string,
	changed map[string]map[int]struct{},
	blocksByFile map[string][]blockWithCount,
	stats map[string]*fileStat,
) *DiffSummary {
	summary := &DiffSummary{Base: base}
	for file, fileLines := range changed {
		if len(fileLines) == 0 {
			continue
		}
		fs, ok := stats[file]
		if !ok {
			continue
		}
		ds := DiffFileStat{File: file}
		for _, bc := range blocksByFile[file] {
			impacted := false
			for ln := bc.blk.StartLine; ln <= bc.blk.EndLine; ln++ {
				if _, hit := fileLines[ln]; hit {
					impacted = true
					break
				}
			}
			if !impacted {
				continue
			}
			ds.StmtsTotal += bc.blk.NumStmts
			if bc.count > 0 {
				ds.StmtsCovered += bc.blk.NumStmts
			}
		}
		for ln, hits := range fs.hits {
			if _, hit := fileLines[ln]; !hit {
				continue
			}
			ds.LinesTotal++
			if hits > 0 {
				ds.LinesCovered++
			}
		}
		if ds.StmtsTotal == 0 && ds.LinesTotal == 0 {
			continue
		}
		summary.StmtsTotal += ds.StmtsTotal
		summary.StmtsCovered += ds.StmtsCovered
		summary.LinesTotal += ds.LinesTotal
		summary.LinesCovered += ds.LinesCovered
		summary.Files = append(summary.Files, ds)
	}
	sort.Slice(summary.Files, func(i, j int) bool {
		return summary.Files[i].File < summary.Files[j].File
	})
	return summary
}
