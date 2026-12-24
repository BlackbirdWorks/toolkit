package coverage_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
)

// 5 code lines, one covered (20% lines); 8 of 12 statements covered (66.67%).
const (
	metricSrc = "package a\n\nfunc F() { a(); b(); c(); d(); e(); f(); g(); h() }\nvar v1 = 1\nvar v2 = 2\nvar v3 = 3\nvar v4 = 4\n"
	metricOut = "mode: atomic\n" +
		rootMod + "/a/a.go:3.1,3.50 8 1\n" +
		rootMod + "/a/a.go:4.1,4.12 1 0\n" +
		rootMod + "/a/a.go:5.1,5.12 1 0\n" +
		rootMod + "/a/a.go:6.1,6.12 1 0\n" +
		rootMod + "/a/a.go:7.1,7.12 1 0\n"
)

func TestReportConfigMetric(t *testing.T) {
	t.Parallel()

	f := func(v float64) *float64 { return &v }

	tests := []struct {
		name       string
		yaml       string
		minLine    *float64
		minStmt    *float64
		pkgMin     []string
		fileMin    []string
		wantErr    bool
		wantStderr string
	}{
		{name: "total passes on stmt", yaml: "threshold:\n  total: 60\n"},
		{
			name:       "total fails on stmt",
			yaml:       "threshold:\n  total: 70\n",
			wantErr:    true,
			wantStderr: "total statement coverage 66.67%",
		},
		{name: "package passes on stmt", yaml: "threshold:\n  package: 60\n"},
		{
			name:       "package fails on stmt",
			yaml:       "threshold:\n  package: 70\n",
			wantErr:    true,
			wantStderr: "package a statement coverage 66.67%",
		},
		{name: "file passes on stmt", yaml: "threshold:\n  file: 60\n"},
		{
			name:       "file fails on stmt",
			yaml:       "threshold:\n  file: 70\n",
			wantErr:    true,
			wantStderr: "file a/a.go statement coverage 66.67%",
		},
		{
			name: "package override passes on stmt",
			yaml: "override:\n  - package: " + rootMod + "/a\n    threshold: 60\n",
		},
		{
			name:    "package override fails on stmt",
			yaml:    "override:\n  - package: " + rootMod + "/a\n    threshold: 70\n",
			wantErr: true, wantStderr: "package a statement coverage 66.67%",
		},
		{name: "file override passes on stmt", yaml: "override:\n  - file: a/a.go\n    threshold: 60\n"},
		{
			name: "file override fails on stmt", yaml: "override:\n  - file: a/a.go\n    threshold: 70\n",
			wantErr: true, wantStderr: "file a/a.go statement coverage 66.67%",
		},
		{
			name:       "min-line gates on line",
			yaml:       "threshold:\n  total: 60\n",
			minLine:    f(50),
			wantErr:    true,
			wantStderr: "total line coverage 20.00%",
		},
		{name: "min-line alongside config total", yaml: "threshold:\n  total: 60\n", minLine: f(10)},
		{name: "min-stmt overrides config total", yaml: "threshold:\n  total: 90\n", minStmt: f(60)},
		{
			name:       "package-min stays line",
			pkgMin:     []string{"a=50"},
			wantErr:    true,
			wantStderr: "package a line coverage 20.00%",
		},
		{
			name:       "file-min stays line",
			fileMin:    []string{"a/a.go=50"},
			wantErr:    true,
			wantStderr: "file a/a.go line coverage 20.00%",
		},
		{
			name: "flag override beats config default", yaml: "threshold:\n  package: 90\n", pkgMin: []string{"a=10"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			writeFile(t, dir, "go.mod", "module "+rootMod+"\n\ngo 1.24\n")
			writeFile(t, dir, "a/a.go", metricSrc)
			p := writeFile(t, dir, "p.out", metricOut)
			cmd := coverage.ReportCmd{
				Profiles: []string{p}, Root: dir, MinLine: tc.minLine, MinStmt: tc.minStmt,
				PackageMin: tc.pkgMin, FileMin: tc.fileMin,
			}
			if tc.yaml != "" {
				cmd.Config = writeFile(t, dir, ".testcoverage.yml", tc.yaml)
			}
			rt, _, stderr := makeRT("", "")
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, stderr.String(), tc.wantStderr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestReportConfigMetricLCOV(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		yaml       string
		wantErr    bool
		wantStderr string
	}{
		{
			name:       "total gates on line",
			yaml:       "threshold:\n  total: 60\n",
			wantErr:    true,
			wantStderr: "total line coverage 50.00%",
		},
		{
			name:       "file gates on line",
			yaml:       "threshold:\n  file: 60\n",
			wantErr:    true,
			wantStderr: "line coverage 50.00%",
		},
		{name: "total passes on line", yaml: "threshold:\n  total: 40\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			info := writeFile(t, dir, "c.info", "SF:src/a.rs\nDA:1,1\nDA:2,0\nend_of_record\n")
			cfg := writeFile(t, dir, ".testcoverage.yml", tc.yaml)
			rt, _, stderr := makeRT("", "")
			err := (&coverage.ReportCmd{Profiles: []string{info}, Root: dir, Format: "lcov", Config: cfg}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, stderr.String(), tc.wantStderr)
				return
			}
			require.NoError(t, err)
		})
	}
}
