package coverage_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
)

func TestReportThresholdsAndHeading(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setup      func(t *testing.T, dir string) coverage.ReportCmd
		wantErr    bool
		wantStdout []string
		wantStderr []string
	}{
		{
			name: "custom title and header-file applied to Go report",
			setup: func(t *testing.T, dir string) coverage.ReportCmd {
				t.Helper()
				writeFile(t, dir, "go.mod", "module "+rootMod+"\n\ngo 1.24\n")
				writeFile(t, dir, "a/a.go", goA)
				hdr := writeFile(t, dir, "header.md", "Intro paragraph")
				p := writeFile(t, dir, "p.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,7.2 4 1\n")
				return coverage.ReportCmd{
					Profiles:   []string{p},
					Root:       dir,
					Title:      "### My Coverage Report",
					HeaderFile: hdr,
				}
			},
			wantStdout: []string{"Intro paragraph\n\n### My Coverage Report\n"},
		},
		{
			name: "package-min and file-min overrides fail when below minimum",
			setup: func(t *testing.T, dir string) coverage.ReportCmd {
				t.Helper()
				writeFile(t, dir, "go.mod", "module "+rootMod+"\n\ngo 1.24\n")
				writeFile(t, dir, "a/a.go", goA)
				p := writeFile(t, dir, "p.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,4.2 1 1\n"+rootMod+"/a/a.go:6.2,7.2 1 0\n")
				return coverage.ReportCmd{
					Profiles:   []string{p},
					Root:       dir,
					PackageMin: []string{"a=80"},
					FileMin:    []string{"a/a.go=90"},
				}
			},
			wantErr:    true,
			wantStderr: []string{"package a line coverage", "file a/a.go line coverage"},
		},
		{
			name: "config YAML supports threshold, override, and exclude sequence",
			setup: func(t *testing.T, dir string) coverage.ReportCmd {
				t.Helper()
				writeFile(t, dir, "go.mod", "module "+rootMod+"\n\ngo 1.24\n")
				writeFile(t, dir, "a/a.go", goA)
				writeFile(t, dir, "skip/s.go", goA)
				cfg := writeFile(t, dir, ".testcoverage.yml", `
threshold:
  total: 80
  package: 70
override:
  - package: `+rootMod+`/a
    threshold: 50
exclude:
  - packages:
      - skip/
`)
				p := writeFile(t, dir, "p.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,7.2 4 1\n"+rootMod+"/skip/s.go:3.10,7.2 4 0\n")
				return coverage.ReportCmd{
					Profiles: []string{p},
					Root:     dir,
					Config:   cfg,
				}
			},
			wantStdout: []string{"TOTAL_LINE_COVERAGE=100.00"},
		},
		{
			name: "invalid package-min fails",
			setup: func(t *testing.T, dir string) coverage.ReportCmd {
				t.Helper()
				p := writeFile(t, dir, "p.out", "mode: atomic\n")
				return coverage.ReportCmd{
					Profiles:   []string{p},
					Root:       dir,
					PackageMin: []string{"missing-equals"},
				}
			},
			wantErr: true,
		},
		{
			name: "missing header-file fails",
			setup: func(t *testing.T, dir string) coverage.ReportCmd {
				t.Helper()
				writeFile(t, dir, "go.mod", "module "+rootMod+"\n\ngo 1.24\n")
				writeFile(t, dir, "a/a.go", goA)
				p := writeFile(t, dir, "p.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,7.2 4 1\n")
				return coverage.ReportCmd{
					Profiles:   []string{p},
					Root:       dir,
					HeaderFile: filepath.Join(dir, "nope.md"),
				}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			cmd := tc.setup(t, dir)
			rt, stdout, stderr := makeRT("", "")
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			for _, want := range tc.wantStdout {
				assert.Contains(t, stdout.String(), want)
			}
			for _, want := range tc.wantStderr {
				assert.Contains(t, stderr.String(), want)
			}
		})
	}

	// Ensure ParseThresholdConfigFile handles exclude mapping as well.
	t.Run("config YAML exclude mapping", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "cov.yml")
		require.NoError(t, os.WriteFile(cfgPath, []byte("threshold:\n  total: 90\noverride:\n  - path: foo/bar.go\n    threshold: 50\nexclude:\n  paths:\n    - gen/\n"), 0o600))
		_, err := coverage.ParseThresholdConfigFile(cfgPath)
		require.NoError(t, err)
	})
}
