package gha_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/gha"
)

func TestLookup(t *testing.T) {
	t.Parallel()

	env := map[string]string{
		"GITHUB_OUTPUT":       "/tmp/out",
		"GITHUB_ENV":          "/tmp/env",
		"GITHUB_STEP_SUMMARY": "/tmp/sum",
	}
	lookup := func(k string) (string, bool) {
		v, ok := env[k]
		return v, ok
	}

	tests := []struct {
		name string
		fn   func() string
		want string
	}{
		{name: "output path", fn: func() string { return gha.OutputPath(lookup) }, want: "/tmp/out"},
		{name: "env path", fn: func() string { return gha.EnvPath(lookup) }, want: "/tmp/env"},
		{name: "summary path", fn: func() string { return gha.SummaryPath(lookup) }, want: "/tmp/sum"},
		{name: "nil lookup returns empty", fn: func() string { return gha.Lookup(nil, "GITHUB_OUTPUT") }, want: ""},
		{name: "missing key returns empty", fn: func() string { return gha.Lookup(lookup, "MISSING") }, want: ""},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.fn())
		})
	}
}

func TestWriteOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		useDir    bool
		emptyPath bool
		key       string
		value     string
		wantErr   bool
		wantSub   string
	}{
		{name: "empty path is no-op", emptyPath: true, key: "k", value: "v"},
		{name: "single line output", key: "simple", value: "value", wantSub: "simple=value\n"},
		{name: "multiline output uses heredoc", key: "multi", value: "one\ntwo", wantSub: "multi<<EOF_"},
		{name: "directory path returns error", useDir: true, key: "k", value: "v", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := ""
			if tc.useDir {
				path = t.TempDir()
			} else if !tc.emptyPath {
				path = filepath.Join(t.TempDir(), "output")
			}

			err := gha.WriteOutput(path, tc.key, tc.value)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if path != "" {
				data, readErr := os.ReadFile(path)
				require.NoError(t, readErr)
				assert.Contains(t, string(data), tc.wantSub)
			}
		})
	}
}

func TestWriteOutputs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		useDir    bool
		emptyPath bool
		kv        map[string]string
		wantErr   bool
		check     func(t *testing.T, text string)
	}{
		{name: "empty path is no-op", emptyPath: true, kv: map[string]string{"a": "1"}},
		{name: "empty map is no-op", kv: map[string]string{}},
		{
			name: "sorted multiline and single line values",
			kv:   map[string]string{"b": "two", "a": "one\nline2"},
			check: func(t *testing.T, text string) {
				t.Helper()
				assert.Contains(t, text, "b=two\n")
				assert.Contains(t, text, "a<<EOF_")
				assert.Contains(t, text, "\none\nline2\nEOF_")
				assert.Less(t, strings.Index(text, "a<<EOF_"), strings.Index(text, "b=two"))
			},
		},
		{name: "directory path returns error", useDir: true, kv: map[string]string{"a": "1"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := ""
			if tc.useDir {
				path = t.TempDir()
			} else if !tc.emptyPath {
				path = filepath.Join(t.TempDir(), "outputs")
			}

			err := gha.WriteOutputs(path, tc.kv)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.check != nil {
				data, readErr := os.ReadFile(path)
				require.NoError(t, readErr)
				tc.check(t, string(data))
			}
		})
	}
}

func TestWriteEnv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		emptyPath bool
		useDir    bool
		key       string
		value     string
		wantErr   bool
		want      string
	}{
		{name: "empty path is no-op", emptyPath: true, key: "K", value: "V"},
		{name: "writes env line", key: "GOCACHE", value: "/mnt/gocache", want: "GOCACHE=/mnt/gocache\n"},
		{name: "directory path returns error", useDir: true, key: "K", value: "V", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := ""
			if tc.useDir {
				path = t.TempDir()
			} else if !tc.emptyPath {
				path = filepath.Join(t.TempDir(), "env")
			}

			err := gha.WriteEnv(path, tc.key, tc.value)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if path != "" {
				data, readErr := os.ReadFile(path)
				require.NoError(t, readErr)
				assert.Equal(t, tc.want, string(data))
			}
		})
	}
}

func TestAppendSummary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		emptyPath bool
		useDir    bool
		markdown  string
		wantErr   bool
		want      string
	}{
		{name: "empty path is no-op", emptyPath: true, markdown: "## Title"},
		{name: "empty markdown is no-op", markdown: ""},
		{name: "appends newline when missing", markdown: "## Title", want: "## Title\n"},
		{name: "preserves existing newline", markdown: "## Done\n", want: "## Done\n"},
		{name: "directory path returns error", useDir: true, markdown: "## Title", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := ""
			if tc.useDir {
				path = t.TempDir()
			} else if !tc.emptyPath {
				path = filepath.Join(t.TempDir(), "summary.md")
			}

			err := gha.AppendSummary(path, tc.markdown)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.want != "" {
				data, readErr := os.ReadFile(path)
				require.NoError(t, readErr)
				assert.Equal(t, tc.want, string(data))
			}
		})
	}
}

func TestAnnotations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		call func(w *bytes.Buffer)
		want string
	}{
		{
			name: "error with escaped file and multiline message",
			call: func(w *bytes.Buffer) { gha.ErrorAnnotation(w, "a:b,c.go", "100%\r\nline2") },
			want: "::error file=a%3Ab%2Cc.go::100%25%0D%0Aline2\n",
		},
		{
			name: "error without file",
			call: func(w *bytes.Buffer) { gha.ErrorAnnotation(w, "", "boom") },
			want: "::error::boom\n",
		},
		{
			name: "warning",
			call: func(w *bytes.Buffer) { gha.WarningAnnotation(w, "heads up") },
			want: "::warning::heads up\n",
		},
		{
			name: "notice",
			call: func(w *bytes.Buffer) { gha.NoticeAnnotation(w, "fyi") },
			want: "::notice::fyi\n",
		},
		{
			name: "nil writer is no-op",
			call: func(_ *bytes.Buffer) { gha.ErrorAnnotation(nil, "f", "ignored") },
			want: "",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			tc.call(&buf)
			assert.Equal(t, tc.want, buf.String())
		})
	}
}
