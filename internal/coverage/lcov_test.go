package coverage_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
)

func TestLCOVMergeAndReport(t *testing.T) {
	t.Parallel()

	t.Run("merge combines duplicate DA counts and expands directory *.info", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		writeFile(t, dir, "parts/a.info", "TN:\nSF:/w/crates/a/src/lib.rs\nDA:1,0\nDA:2,1\nFN:1,foo\nend_of_record\n")
		writeFile(t, dir, "parts/b.info", "SF:/w/crates/a/src/lib.rs\nDA:1,2\nDA:2,0\nDA:3,0\nend_of_record\n")
		outFile := filepath.Join(dir, "merged.info")

		rt, _, _ := makeRT("", "")
		err := (&coverage.MergeCmd{
			Profiles: []string{filepath.Join(dir, "parts")},
			Output:   outFile,
			Format:   "auto",
		}).Run(rt)
		require.NoError(t, err)

		data, readErr := os.ReadFile(outFile)
		require.NoError(t, readErr)
		text := string(data)
		assert.Contains(t, text, "SF:/w/crates/a/src/lib.rs\n")
		assert.Contains(t, text, "DA:1,2\n")
		assert.Contains(t, text, "DA:2,1\n")
		assert.Contains(t, text, "DA:3,0\n")
		assert.Contains(t, text, "LF:3\nLH:2\nend_of_record\n")
	})

	t.Run("merge fails on missing input file", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		rt, _, _ := makeRT("", "")
		err := (&coverage.MergeCmd{
			Profiles: []string{filepath.Join(dir, "missing.info")},
			Format:   "lcov",
		}).Run(rt)
		require.Error(t, err)
	})

	t.Run("ports semaffore coverage-report.py table and range semantics", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		var fullBuf strings.Builder
		fullBuf.WriteString("SF:/w/crates/a/src/full.rs\n")
		for n := 1; n <= 9; n++ {
			fullBuf.WriteString("DA:" + string(rune('0'+n)) + ",1\n")
		}
		fullBuf.WriteString("DA:10,0\nend_of_record\n")
		fullBuf.WriteString(
			"SF:/w/crates/b/src/low.rs\nDA:4,2\nDA:5,0\nDA:8,0\nDA:9,1\nDA:12,0\nDA:13,1\nDA:20,0\nDA:21,0\nend_of_record\n",
		)
		fullBuf.WriteString("SF:/w/crates/semaffore-testhelpers/src/lib.rs\nDA:1,0\nDA:2,1\nend_of_record\n")
		fullBuf.WriteString("SF:/w/fuzz/src/lib.rs\nDA:1,0\nend_of_record\n")

		fullPath := writeFile(t, dir, "full.info", fullBuf.String())
		plainPath := writeFile(t, dir, "plain.info", strings.Replace(fullBuf.String(), "DA:4,2", "DA:4,0", 1))
		mergedPath := filepath.Join(dir, "out.info")
		outPath := filepath.Join(dir, "gh.out")
		sumPath := filepath.Join(dir, "gh.sum")
		floor := 90.0
		minLine := 90.0

		rt, stdout, _ := makeRT(outPath, sumPath)
		err := (&coverage.ReportCmd{
			Profiles:         []string{fullPath},
			Root:             dir,
			Format:           "auto",
			Include:          []string{"crates/**"},
			Exclude:          []string{"crates/semaffore-testhelpers/**"},
			ShowExcluded:     true,
			GroupDepth:       2,
			Compare:          []string{"Without the emulator tests=" + plainPath},
			FilesUnder:       &floor,
			MinLine:          &minLine,
			Merged:           mergedPath,
			WriteStepSummary: true,
		}).Run(rt)
		require.Error(t, err)

		got := stdout.String()
		assert.Contains(t, got, "## Coverage\n")
		assert.Contains(t, got, "| `crates/a` | 10 | 90.0% | 90.0% |")
		assert.Contains(t, got, "| `crates/b` | 8 | 37.5% | 25.0% |")
		assert.Contains(t, got, "| `crates/semaffore-testhelpers` (not in the total) | 2 | 50.0% | 50.0% |")
		// 12/18 = 66.666..., truncated to 66.6%
		assert.Contains(t, got, "| **total** | 18 | 66.6% | 61.1% |")
		assert.Contains(t, got, "### Files under 90%")
		assert.Contains(t, got, "| `crates/b/src/low.rs` | 8 | 37.5% | 5-8, 12, 20-21 |")
		assert.NotContains(t, got, "crates/a/src/full.rs")
		assert.NotContains(t, got, "fuzz/src/lib.rs")

		// Summary and outputs are written even when the floor fails.
		sumData, readErr := os.ReadFile(sumPath)
		require.NoError(t, readErr)
		assert.Contains(t, string(sumData), "| **total** | 18 | 66.6% | 61.1% |")

		outData, readErr := os.ReadFile(outPath)
		require.NoError(t, readErr)
		assert.Contains(t, string(outData), "line-coverage=66.67\n")
		assert.Contains(t, string(outData), "lines-covered=12\n")
		assert.Contains(t, string(outData), "lines-total=18\n")
		assert.Contains(t, string(outData), "passed=false\n")
		assert.NotContains(t, string(outData), "stmt-coverage=")
	})

	t.Run("empty LCOV in scope returns error", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		empty := writeFile(t, dir, "empty.info", "")
		rt, _, _ := makeRT("", "")
		err := (&coverage.ReportCmd{
			Profiles: []string{empty},
			Root:     dir,
			Format:   "lcov",
		}).Run(rt)
		require.Error(t, err)
	})

	t.Run("invalid DA line returns error", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		bad := writeFile(t, dir, "bad.info", "SF:a.rs\nDA:oops\nend_of_record\n")
		rt, _, _ := makeRT("", "")
		err := (&coverage.ReportCmd{
			Profiles: []string{bad},
			Root:     dir,
			Format:   "lcov",
		}).Run(rt)
		require.Error(t, err)
	})

	t.Run("accepts signed +N and -0 DA line numbers and rejects -1", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		okPath := writeFile(t, dir, "signed.info", "SF:a.rs\nDA:+5,2\nDA:-0,1\nend_of_record\n")
		files, err := coverage.ReadLCOVFiles([]string{okPath})
		require.NoError(t, err)
		assert.Equal(t, uint64(2), files["a.rs"][5])
		assert.Equal(t, uint64(1), files["a.rs"][0])

		badPath := writeFile(t, dir, "neg.info", "SF:a.rs\nDA:-1,1\nend_of_record\n")
		_, err = coverage.ReadLCOVFiles([]string{badPath})
		require.Error(t, err)
	})

	t.Run("reports lowest-index error when multiple LCOV files fail", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		var bigBuf strings.Builder
		bigBuf.WriteString("SF:big.rs\n")
		for i := 1; i <= 5000; i++ {
			bigBuf.WriteString("DA:" + formatInt(i) + ",1\n")
		}
		bigBuf.WriteString("DA:bad\nend_of_record\n")
		p1 := writeFile(t, dir, "bad1.info", bigBuf.String())
		p2 := writeFile(t, dir, "bad2.info", "SF:s.rs\nDA:bad\nend_of_record\n")
		_, err := coverage.ReadLCOVFiles([]string{p1, p2})
		require.ErrorContains(t, err, "bad1.info")
	})

	t.Run("truncates 89.95 percent to 89.9 percent", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		var buf strings.Builder
		buf.WriteString("SF:crates/x/src/lib.rs\n")
		for i := 1; i <= 1799; i++ {
			buf.WriteString("DA:" + formatInt(i) + ",1\n")
		}
		for i := 1800; i <= 2000; i++ {
			buf.WriteString("DA:" + formatInt(i) + ",0\n")
		}
		buf.WriteString("end_of_record\n")
		p := writeFile(t, dir, "cut.info", buf.String())
		floor := 90.0
		rt, stdout, _ := makeRT("", "")
		err := (&coverage.ReportCmd{
			Profiles:   []string{p},
			Root:       dir,
			Format:     "lcov",
			FilesUnder: &floor,
			GroupDepth: 2,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "| `crates/x/src/lib.rs` | 2000 | 89.9% |")
		assert.NotContains(t, stdout.String(), "90.0%")
	})
}

func formatInt(n int) string {
	var b [20]byte
	i := len(b)
	for {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
		if n == 0 {
			return string(b[i:])
		}
	}
}
