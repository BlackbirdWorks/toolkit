package lint_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/lint"
)

func TestModImpactCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setup      func(t *testing.T, dir string)
		wantErr    bool
		wantStdout string
	}{
		{
			name: "detects package importing bumped require module",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n\nrequire example.com/dep v1.0.0\n")
				writeFile(t, dir, "pkg/uses/uses.go", "package uses\n\nimport _ \"example.com/dep\"\n")
				writeFile(t, dir, "pkg/other/other.go", "package other\n\nfunc O() {}\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")

				runGit(t, dir, "checkout", "-q", "-b", "feat")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n\nrequire example.com/dep v1.1.0\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "bump dep")
			},
			wantStdout: "pkg/uses\n",
		},
		{
			name: "detects package importing changed local replace directive",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "fakeold1/go.mod", "module example.com/old\n\ngo 1.24\n")
				writeFile(t, dir, "fakeold1/old.go", "package old\n")
				writeFile(t, dir, "fakeold2/go.mod", "module example.com/old\n\ngo 1.24\n")
				writeFile(t, dir, "fakeold2/old.go", "package old\n")
				writeFile(t, dir, "go.mod", "module example.com/lm\n\ngo 1.24\n\nrequire example.com/old v0.0.0\nreplace example.com/old => ./fakeold1\n")
				writeFile(t, dir, "pkg/a/a.go", "package a\nfunc A() {}\n")
				writeFile(t, dir, "pkg/a/a_test.go", "package a\nimport _ \"example.com/old\"\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")

				runGit(t, dir, "checkout", "-q", "-b", "feat")
				writeFile(t, dir, "go.mod", "module example.com/lm\n\ngo 1.24\n\nrequire example.com/old v0.0.0\nreplace example.com/old => ./fakeold2\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "change replace")
			},
			wantStdout: "pkg/a\n",
		},
		{
			name: "unchanged go.mod produces empty output",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
			},
			wantStdout: "",
		},
		{
			name: "removed go.mod returns cleanly",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")

				runGit(t, dir, "checkout", "-q", "-b", "rm")
				require.NoError(t, os.Remove(filepath.Join(dir, "go.mod")))
				runGit(t, dir, "add", "-A")
				runGit(t, dir, "commit", "-q", "-m", "remove go.mod")
			},
			wantStdout: "",
		},
		{
			name: "invalid go.mod returns error",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				writeFile(t, dir, "go.mod", "not a valid gomod\n")
			},
			wantErr: true,
		},
		{
			name:    "non-git dir returns error",
			setup:   func(_ *testing.T, _ string) {},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			tc.setup(t, dir)
			rt, stdout, _ := makeRT(nil, nil)
			err := (&lint.ModImpactCmd{Base: "main", Dir: dir}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantStdout, stdout.String())
		})
	}
}
