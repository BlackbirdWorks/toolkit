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

func TestNotesFooter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		files   map[string]string
		note    string
		want    string
		wantOut string
	}{
		{
			name: "no file", note: "A note.",
			want:    "### Title\nA note.\n```\nnot measured\n```\n",
			wantOut: "0 report files used\n",
		},
		{
			name:    "files in name order",
			files:   map[string]string{"b.txt": "bee", "a.txt": "ay\n"},
			want:    "### Title\n```\nay\nbee\n```\n",
			wantOut: "2 report files used\n",
		},
		{
			name:    "only empty files",
			files:   map[string]string{"a.txt": ""},
			want:    "### Title\n```\nnot measured\n```\n",
			wantOut: "0 report files used\n",
		},
		{
			name:    "empty file is skipped",
			files:   map[string]string{"a.txt": "", "b.txt": "bee\n"},
			want:    "### Title\n```\nbee\n```\n",
			wantOut: "1 report files used\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, content := range tc.files {
				require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644))
			}
			var stdout bytes.Buffer
			out := filepath.Join(dir, "footer.md")
			err := (&release.NotesFooterCmd{
				Title: "Title", Note: tc.note, Empty: "not measured", Out: out,
				Globs: []string{filepath.Join(dir, "*.txt")},
			}).Run(&runtime.Runtime{Ctx: context.Background(), Stdout: &stdout})
			require.NoError(t, err)
			data, err := os.ReadFile(out)
			require.NoError(t, err)
			assert.Equal(t, tc.want, string(data))
			assert.Equal(t, tc.wantOut, stdout.String())
		})
	}
}
