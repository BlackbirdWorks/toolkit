package golden_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
)

var (
	//go:embed testdata/config.yaml
	configYAML string
	//go:embed testdata/manifest.yaml
	manifestYAML string
)

const (
	rows   = "crates/a/tests/golden/rows.jsonl"
	answer = "crates/a/tests/answers/one.txt"
	hand   = "crates/a/tests/fixtures/deep/in.yaml"
)

// conflict leaves name unmerged: one index entry for each of the three stages.
func conflict(t *testing.T, root, name string) {
	t.Helper()
	hash, err := exec.Command("git", "-C", root, "rev-parse", ":"+name).Output()
	require.NoError(t, err)
	var stages strings.Builder
	for stage := 1; stage <= 3; stage++ {
		fmt.Fprintf(&stages, "100644 %s %d\t%s\n", strings.TrimSpace(string(hash)), stage, name)
	}
	git(t, root, "rm", "-q", "--cached", name)
	cmd := exec.Command("git", "-C", root, "update-index", "--index-info")
	cmd.Stdin = strings.NewReader(stages.String())
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, string(out))
}

// tree is a repository that passes; a nil value in changes removes a file, any other writes it.
func tree(t *testing.T, changes map[string]*string) string {
	t.Helper()
	files := map[string]string{
		"golden.yaml":         configYAML,
		"tools/manifest.yaml": manifestYAML,
		"tools/rows/main.go":  "package main\n",
		"tools/drift.sh":      "#!/bin/sh\n",
		"crates/a/tests/t.rs": "",
		"crates/a/src/x.txt":  "",
		rows:                  "{}\n",
		answer:                "1\n",
		hand:                  "a: 1\n",
	}
	for name, content := range changes {
		if content == nil {
			delete(files, name)
			continue
		}
		files[name] = *content
	}
	root := t.TempDir()
	for name, content := range files {
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	git(t, root, "init", "-q")
	git(t, root, "add", "-A", "-f")
	return root
}

func git(t *testing.T, root string, args ...string) {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput()
	require.NoError(t, err, string(out))
}

func run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = cli.Main(context.Background(), append([]string{"golden", "manifest"}, args...), nil, &out, &errOut,
		func(string) (string, bool) { return "", false }, cli.BuildInfo{})
	return code, out.String(), errOut.String()
}

func text(s string) *string { return &s }

func TestManifest(t *testing.T) {
	t.Parallel()
	const summary = "manifest: 2 recorded files, 1 others, 0 problems\n"
	tests := []struct {
		name       string
		changes    map[string]*string
		unmerged   string
		wantStdout string
		wantStderr string
		wantCode   int
	}{
		{name: "clean", wantStdout: summary},
		{name: "unmerged file is one file", unmerged: rows, wantStdout: summary},
		{
			name:       "blank recorder is no recorder",
			changes:    map[string]*string{"tools/manifest.yaml": text(manifestYAML + "    recorder: \"  \"\n")},
			wantStdout: summary,
		},
		{
			name:       "missing file",
			changes:    map[string]*string{rows: nil},
			wantCode:   1,
			wantStdout: "manifest: 1 recorded files, 1 others, 1 problems\n",
			wantStderr: "::error::tools/manifest.yaml: " + rows + " matches no file\n",
		},
		{
			name:       "changed content is not part of the manifest",
			changes:    map[string]*string{rows: text("other\n")},
			wantStdout: summary,
		},
		{
			name:       "unlisted file",
			changes:    map[string]*string{"crates/b/tests/new.json": text("")},
			wantCode:   1,
			wantStdout: "manifest: 2 recorded files, 2 others, 1 problems\n",
			wantStderr: "::error::crates/b/tests/new.json is not in tools/manifest.yaml: " +
				"name its recorder, or say why it has none\n",
		},
		{
			name:       "missing recorder",
			changes:    map[string]*string{"tools/drift.sh": nil},
			wantCode:   1,
			wantStdout: "manifest: 2 recorded files, 1 others, 1 problems\n",
			wantStderr: "::error::tools/manifest.yaml: there is no recorder tools/drift.sh\n",
		},
		{
			name: "file in two entries",
			changes: map[string]*string{"tools/manifest.yaml": text(manifestYAML +
				"  - path: crates/a/tests/golden/*\n    reason: again\n")},
			wantCode:   1,
			wantStdout: "manifest: 2 recorded files, 1 others, 1 problems\n",
			wantStderr: "::error::" + rows + " matches several entries of tools/manifest.yaml: " +
				rows + ", crates/a/tests/golden/*\n",
		},
		{
			name: "json files",
			changes: map[string]*string{
				"golden.yaml": text(`{"manifest":"tools/manifest.yaml","recorders":"tools",` +
					`"files":["crates/*/tests/**"],"exclude":["**.rs"]}`),
			},
			wantStdout: summary,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := tree(t, tt.changes)
			if tt.unmerged != "" {
				conflict(t, root, tt.unmerged)
			}
			code, stdout, stderr := run(t, "--root", root, "--config", filepath.Join(root, "golden.yaml"))
			assert.Equal(t, tt.wantCode, code)
			assert.Equal(t, tt.wantStdout, stdout)
			assert.Equal(t, tt.wantStderr, stderr)
		})
	}
}

func TestManifestCompared(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		compared   func(root, link string) string
		linkedRoot bool
		wantStderr string
		wantCode   int
	}{
		{
			name: "same, relative and absolute",
			compared: func(root, _ string) string {
				return "./" + rows + "\r\n\n" + filepath.Join(root, answer) + "\n"
			},
		},
		{
			name:       "linked root, physical paths",
			linkedRoot: true,
			compared: func(root, _ string) string {
				return filepath.Join(root, rows) + "\n" + filepath.Join(root, answer) + "\n"
			},
		},
		{
			name: "physical root, linked paths",
			compared: func(_, link string) string {
				return filepath.Join(link, rows) + "\n" + filepath.Join(link, answer) + "\n"
			},
		},
		{
			name:       "linked root, path in a missing folder",
			linkedRoot: true,
			compared: func(root, _ string) string {
				return rows + "\n" + answer + "\n" + filepath.Join(root, "crates/gone/tests/x") + "\n"
			},
			wantCode:   1,
			wantStderr: "::error::crates/gone/tests/x was compared and is not marked recorded\n",
		},
		{
			name:     "not compared and not recorded",
			compared: func(string, string) string { return rows + "\n" + hand + "\n" },
			wantCode: 1,
			wantStderr: "::error::" + answer + " is marked recorded and was not compared\n" +
				"::error::" + hand + " was compared and is not marked recorded\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := tree(t, nil)
			link := filepath.Join(t.TempDir(), "link")
			require.NoError(t, os.Symlink(root, link))
			list := filepath.Join(t.TempDir(), "compared")
			require.NoError(t, os.WriteFile(list, []byte(tt.compared(root, link)), 0o600))
			given := root
			if tt.linkedRoot {
				given = link
			}
			code, _, stderr := run(t, "--root", given, "--config", filepath.Join(root, "golden.yaml"),
				"--compared", list)
			assert.Equal(t, tt.wantCode, code)
			assert.Equal(t, tt.wantStderr, stderr)
		})
	}
}

func TestManifestJSON(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		changes  map[string]*string
		want     string
		wantCode int
	}{
		{name: "clean", want: `{"recorded":2,"others":1,"problems":[]}`},
		{
			name:     "problem",
			changes:  map[string]*string{hand: nil},
			wantCode: 1,
			want: `{"recorded":2,"others":0,"problems":[{"kind":"no-file","entry":"crates/a/tests/fixtures/**",` +
				`"message":"tools/manifest.yaml: crates/a/tests/fixtures/** matches no file"}]}`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := tree(t, tt.changes)
			code, stdout, stderr := run(t, "--root", root, "--config", filepath.Join(root, "golden.yaml"), "--json")
			assert.Equal(t, tt.wantCode, code)
			assert.Empty(t, stderr)
			require.True(t, json.Valid([]byte(stdout)))
			assert.JSONEq(t, tt.want, stdout)
		})
	}
}

func TestManifestUnusable(t *testing.T) {
	t.Parallel()
	manifest := func(s string) map[string]*string { return map[string]*string{"tools/manifest.yaml": text(s)} }
	config := func(s string) map[string]*string { return map[string]*string{"golden.yaml": text(s)} }
	tests := []struct {
		name    string
		changes map[string]*string
		args    []string
		want    string
	}{
		{name: "no config file", changes: map[string]*string{"golden.yaml": nil}, want: "open:"},
		{name: "unknown config field", changes: config("manifets: a\n"), want: "not found in type"},
		{name: "no manifest set", changes: config("files: [a]\n"), want: "manifest is not set"},
		{name: "no patterns", changes: config("manifest: a\n"), want: "files lists no pattern"},
		{name: "two documents", changes: config(configYAML + "---\na: 1\n"), want: "want one document"},
		{name: "no manifest file", changes: map[string]*string{"tools/manifest.yaml": nil}, want: "open:"},
		{name: "entry without path", changes: manifest("entries: [{reason: x}]\n"), want: "entry 1 has no path"},
		{name: "entry with neither", changes: manifest("entries: [{path: x}]\n"), want: "want a recorder or a reason"},
		{
			name:    "entry with both",
			changes: manifest("entries: [{path: x, reason: y, recorder: z}]\n"),
			want:    "want a recorder or a reason",
		},
		{name: "no compared file", args: []string{"--compared", "/no/such/file"}, want: "read compared paths"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := tree(t, tt.changes)
			args := append([]string{"--root", root, "--config", filepath.Join(root, "golden.yaml")}, tt.args...)
			code, stdout, stderr := run(t, args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, tt.want)
		})
	}
}

func TestManifestNoRepository(t *testing.T) {
	t.Parallel()
	root := tree(t, nil)
	require.NoError(t, os.RemoveAll(filepath.Join(root, ".git")))
	require.NoError(t, os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: nowhere\n"), 0o600))
	code, _, stderr := run(t, "--root", root, "--config", filepath.Join(root, "golden.yaml"))
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr, "list the tracked files")
}
