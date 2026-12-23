package coverage_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
)

func TestCompilePatterns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		patterns []string
		target   string
		want     bool
	}{
		{name: "directory prefix matches direct child", patterns: []string{"testhelpers/"}, target: "testhelpers/x.go", want: true},
		{name: "directory prefix matches nested child", patterns: []string{"testhelpers/"}, target: "testhelpers/sub/x.go", want: true},
		{name: "directory prefix does not match mid-path", patterns: []string{"testhelpers/"}, target: "cmd/testhelpers/x.go", want: false},
		{name: "directory prefix does not match sibling prefix", patterns: []string{"testhelpers/"}, target: "testhelpersx/x.go", want: false},
		{name: "nested directory prefix matches", patterns: []string{"modules/core/testhelpers/"}, target: "modules/core/testhelpers/x.go", want: true},
		{name: "globstar matches root file", patterns: []string{"**/gen_*.go"}, target: "gen_a.go", want: true},
		{name: "globstar matches nested file", patterns: []string{"**/gen_*.go"}, target: "pkg/deep/gen_a.go", want: true},
		{name: "globstar misses non-matching file", patterns: []string{"**/gen_*.go"}, target: "pkg/gen.go", want: false},
		{name: "question mark matches single char", patterns: []string{"/", "a/?.go"}, target: "a/a.go", want: true},
		{name: "question mark skips multiple chars", patterns: []string{"/", "a/?.go"}, target: "a/ab.go", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			res, err := coverage.CompilePatterns(tc.patterns)
			require.NoError(t, err)
			matched := false
			for _, re := range res {
				if re.MatchString(tc.target) {
					matched = true
					break
				}
			}
			assert.Equal(t, tc.want, matched)
		})
	}
}

func TestLoadPatterns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		missing bool
		want    []string
		wantErr bool
	}{
		{
			name:    "ignores comments and blank lines",
			content: "# comment\n\ntesthelpers/\n**/gen_*.go\n",
			want:    []string{"testhelpers/", "**/gen_*.go"},
		},
		{
			name:    "missing file returns error",
			missing: true,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "exclude.txt")
			if !tc.missing {
				path = writeFile(t, t.TempDir(), "exclude.txt", tc.content)
			}
			got, err := coverage.LoadPatterns(path)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestCheckCodecov(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		missing bool
		want    []string
		wantErr bool
	}{
		{
			name:    "matching ignore list passes regardless of order",
			content: "ignore:\n  - \"**/gen_*.go\"\n  - \"testhelpers/\"\n",
			want:    []string{"testhelpers/", "**/gen_*.go"},
		},
		{
			name:    "missing ignore entry fails",
			content: "ignore:\n  - \"testhelpers/\"\n",
			want:    []string{"testhelpers/", "**/gen_*.go"},
			wantErr: true,
		},
		{
			name:    "invalid yaml fails",
			content: "ignore: [unclosed\n",
			wantErr: true,
		},
		{
			name:    "missing file fails",
			missing: true,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "codecov.yml")
			if !tc.missing {
				path = writeFile(t, t.TempDir(), "codecov.yml", tc.content)
			}
			err := coverage.CheckCodecov(path, tc.want)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
