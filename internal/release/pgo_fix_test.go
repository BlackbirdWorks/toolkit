package release_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestNotesFooterContent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		files map[string]string
		dirs  []string
		want  []string
	}{
		{
			name:  "backticks cannot close the fence",
			files: map[string]string{"a.txt": "```\n@someone\n````x\n"},
			want:  []string{"### T\n`````\n```\n@someone\n````x\n`````\n", "1 report files used\n"},
		},
		{
			name:  "an unreadable match is left out",
			files: map[string]string{"a.txt": "ay\n"}, dirs: []string{"d.txt"},
			want: []string{"### T\n```\nay\n```\n", "::warning::report not used", "1 report files used\n"},
		},
		{
			name: "only unreadable matches", dirs: []string{"d.txt"},
			want: []string{"### T\n```\nnone\n```\n", "0 report files used\n"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, content := range tc.files {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
			}
			for _, name := range tc.dirs {
				require.NoError(t, os.Mkdir(filepath.Join(dir, name), 0o755))
			}
			var stdout bytes.Buffer
			out := filepath.Join(dir, "footer.md")
			require.NoError(t, (&release.NotesFooterCmd{
				Title: "T", Empty: "none", Out: out, Globs: []string{filepath.Join(dir, "*.txt")},
			}).Run(&runtime.Runtime{Ctx: context.Background(), Stdout: &stdout}))
			data, err := os.ReadFile(out)
			require.NoError(t, err)
			got := string(data) + stdout.String()
			for _, want := range tc.want {
				assert.Contains(t, got, want)
			}
		})
	}
}

func TestNotesFooterErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cmd     release.NotesFooterCmd
		wantErr string
	}{
		{name: "bad glob", cmd: release.NotesFooterCmd{Globs: []string{"["}}, wantErr: "glob"},
		{name: "no output directory", cmd: release.NotesFooterCmd{Out: "/nonexistent/f"}, wantErr: "write footer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt, _, _ := makeRT("", "", "")
			require.ErrorContains(t, tc.cmd.Run(rt), tc.wantErr)
		})
	}
}

func TestPrebuiltEnvLinksTheBinaryOnPath(t *testing.T) {
	t.Parallel()

	self, err := os.Executable()
	require.NoError(t, err)
	dir := t.TempDir()
	commitAt(t, dir, "@1700000000 +0000")
	bin := filepath.Join(dir, "toolkit")
	require.NoError(t, os.Symlink(self, bin))
	rt, stdout, _ := makeRT("", "", "")
	rt.LookupEnv = func(k string) (string, bool) {
		if k == "PATH" {
			return t.TempDir() + string(os.PathListSeparator) + dir, true
		}
		return "", false
	}
	require.NoError(t, (&release.PrebuiltEnvCmd{Dir: dir}).Run(rt))
	resolved, err := filepath.EvalSymlinks(self)
	require.NoError(t, err)
	assert.Contains(t, stdout.String(), filepath.Join(dir, "toolkit-import-binary")+" -> "+resolved+"\n")
}

func TestPrebuiltEnvErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// setup returns the command for a repository with one commit
		setup   func(t *testing.T, dir string) release.PrebuiltEnvCmd
		envFile string
		wantErr string
	}{
		{
			name: "not a repository",
			setup: func(t *testing.T, _ string) release.PrebuiltEnvCmd {
				t.Helper()
				empty := t.TempDir()
				return release.PrebuiltEnvCmd{Dir: filepath.Join(empty, "none"), Toolkit: filepath.Join(empty, "t")}
			},
			wantErr: "commit time of HEAD",
		},
		{
			name: "directory of the link is read-only",
			setup: func(t *testing.T, dir string) release.PrebuiltEnvCmd {
				t.Helper()
				locked := filepath.Join(dir, "locked")
				require.NoError(t, os.Mkdir(locked, 0o755))
				bin := filepath.Join(locked, "toolkit")
				require.NoError(t, os.WriteFile(bin, nil, 0o755))
				require.NoError(t, os.Chmod(locked, 0o555))
				t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
				return release.PrebuiltEnvCmd{Dir: dir, Toolkit: bin}
			},
			wantErr: "link toolkit-import-binary",
		},
		{
			name: "parent of the link is a file",
			setup: func(t *testing.T, dir string) release.PrebuiltEnvCmd {
				t.Helper()
				file := filepath.Join(dir, "file")
				require.NoError(t, os.WriteFile(file, nil, 0o644))
				return release.PrebuiltEnvCmd{Dir: dir, Toolkit: filepath.Join(file, "toolkit")}
			},
			wantErr: "not a directory",
		},
		{
			name: "environment file cannot be written",
			setup: func(t *testing.T, dir string) release.PrebuiltEnvCmd {
				t.Helper()
				bin := filepath.Join(dir, "toolkit")
				require.NoError(t, os.WriteFile(bin, nil, 0o755))
				return release.PrebuiltEnvCmd{Dir: dir, Toolkit: bin}
			},
			envFile: "/nonexistent/env",
			wantErr: "/nonexistent/env",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			commitAt(t, dir, "@1700000000 +0000")
			cmd := tc.setup(t, dir)
			rt, _, _ := makeRT("", "", "")
			rt.LookupEnv = func(k string) (string, bool) { return tc.envFile, k == "GITHUB_ENV" }
			require.ErrorContains(t, cmd.Run(rt), tc.wantErr)
		})
	}
}
