//go:build unix

package golden_test

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
)

//go:embed testdata/run.yaml
var runYAML string

const runManifest = `entries:
  - path: data/**
    recorder: rec.sh
`

// runTree is a repository whose recorders reproduce it.
func runTree(t *testing.T, changes map[string]string) string {
	t.Helper()
	files := map[string]string{
		"golden.yaml":               runYAML,
		"tools/manifest.yaml":       runManifest,
		"tools/rec.sh":              "",
		"tools/pin":                 "abc\n",
		"tools/input/rows.jsonl":    "1\n2\n",
		"tools/input/set/a.txt":     "a\n",
		"tools/input/set/README.md": "new\n",
		"data/rows.jsonl":           "1\n2\n",
		"data/meta.jsonl":           "{\"version\":\"old\"}\ntop\n",
		"data/set/a.txt":            "a\n",
		"data/set/README.md":        "hand written\n",
		"data/answers/a.txt":        "a\n",
	}
	for name, content := range changes {
		files[name] = content
	}
	root := t.TempDir()
	for name, content := range files {
		if content == "-" {
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	}
	git(t, root, "init", "-q")
	git(t, root, "add", "-A", "-f")
	return root
}

func runGolden(t *testing.T, root, sub string, extra ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	args := append([]string{"golden", sub, "--config", filepath.Join(root, "golden.yaml"), "--root", root}, extra...)
	code := cli.Main(context.Background(), args, strings.NewReader(""), &out, &errOut,
		func(string) (string, bool) { return "", false }, cli.BuildInfo{})
	return code, out.String(), errOut.String()
}

func TestDrift(t *testing.T) {
	t.Parallel()

	with := func(old, repl string) map[string]string {
		return map[string]string{"golden.yaml": strings.Replace(runYAML, old, repl, 1)}
	}
	tests := []struct {
		name    string
		changes map[string]string
		code    int
		stdout  []string
		stderr  string
	}{
		{name: "same", stdout: []string{
			"same data/rows.jsonl", "same data/meta.jsonl", "same data/set/a.txt", "same data/answers/a.txt",
			"same manifest",
		}},
		{
			name: "changed line", changes: map[string]string{"data/rows.jsonl": "1\n3\n"}, code: 1,
			stdout: []string{`FAIL data/rows.jsonl: differs at compared line 2: tree "3", recorded "2"`},
		},
		{
			name: "only ignored lines against nothing",
			changes: map[string]string{
				"golden.yaml":     strings.Replace(runYAML, `"printf `, `"true || printf `, 1),
				"data/meta.jsonl": "{\"version\":\"old\"}\n",
			},
			stdout: []string{"same data/meta.jsonl"},
		},
		{
			name: "recorders do not share an output directory", code: 1,
			changes: with("  - name: trees\n", "  - name: ./rows\n    steps: [{run: [\"true\"]}]\n"+
				"    outputs: [{path: data/rows.jsonl}]\n  - name: trees\n"),
			stdout: []string{"FAIL data/rows.jsonl: no rows were recorded"},
		},
		{
			name: "shorter", changes: map[string]string{"data/rows.jsonl": "1\n"}, code: 1,
			stdout: []string{"tree ends"},
		},
		{
			name: "long line", changes: map[string]string{"data/rows.jsonl": strings.Repeat("x", 500)}, code: 1,
			stdout: []string{"..."},
		},
		{name: "only the final newline differs", changes: map[string]string{"data/rows.jsonl": "1\n2"}},
		{
			name: "further files ignored",
			changes: map[string]string{
				"golden.yaml": strings.Replace(
					runYAML,
					"data/answers/*.txt",
					"data/answers/*.txt\n        ignoreExtra: true",
					1,
				),
				"tools/input/set/n.txt": "n",
				"data/set/n.txt":        "n",
			},
			stdout: []string{"same data/answers/a.txt"},
		},
		{
			name: "file the recorder no longer writes", changes: map[string]string{"data/set/b.txt": "b"}, code: 1,
			stdout: []string{"FAIL data/set/b.txt: no rows were recorded"},
		},
		{
			name: "file the tree does not hold", changes: map[string]string{"tools/input/set/n.txt": "n"}, code: 1,
			stdout: []string{"FAIL data/set/n.txt: the recorder writes it", "FAIL data/answers/n.txt"},
		},
		{
			name: "recorder fails", code: 1, changes: with("cp rows.jsonl", "exit 4; cp rows.jsonl"),
			stdout: []string{"FAIL rows: did not run", "FAIL data/rows.jsonl: no rows", "same data/set/a.txt"},
		},
		{
			name: "setup fails", code: 1, changes: with("echo resolved-$0", "exit 5"),
			stdout: []string{"FAIL setup:"},
		},
		{
			name: "copy over a file", code: 1, changes: with(`to: "{work}/input"`, "to: tools"),
			stdout: []string{"exists already"},
		},
		{
			name: "copy of nothing", code: 1, changes: with("from: tools/input,", "from: nope,"),
			stdout: []string{"FAIL rows: did not run: copy:"},
		},
		{
			name: "no stdin", code: 1, changes: with("stdin: tools/input/rows.jsonl", "stdin: nope"),
			stdout: []string{"stdin:"},
		},
		{
			name: "no stdout", code: 1, changes: with(`stdout: "{out}/meta.jsonl"`, "stdout: no/such/file"),
			stdout: []string{"stdout:"},
		},
		{
			name: "empty output", code: 1, changes: with("data/answers/*.txt", "data/none/*.md"),
			stdout: []string{"FAIL data/none/*.md: no file"},
		},
		{
			name: "recorded and not compared", code: 1, changes: map[string]string{"data/other": "x"},
			stdout: []string{"data/other is marked recorded and was not compared"},
		},
		{
			name: "no manifest entry file", code: 2, changes: map[string]string{"tools/manifest.yaml": "-"},
			stderr: "open",
		},
		{
			name:    "no commands",
			code:    2,
			changes: map[string]string{"golden.yaml": "files: [a]\n"},
			stderr:  "no recorder",
		},
		{name: "not yaml", code: 2, changes: map[string]string{"golden.yaml": "["}, stderr: "parse"},
		{name: "bad name", code: 2, changes: with("name: trees", "name: rows"), stderr: "repeated"},
		{
			name:    "nothing to run",
			code:    2,
			changes: with("capture: resolved", "capture: resolved\n  - dir: x"),
			stderr:  "nothing to run",
		},
		{name: "escaping output", code: 2, changes: with("data/set/", "../set/"), stderr: "below the root"},
		{name: "bad ignore", code: 2, changes: with(`'^\{"version":'`, "'('"), stderr: "ignore"},
		{name: "no ref file", code: 2, changes: map[string]string{"tools/pin": "-"}, stderr: "refFile"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := runTree(t, tc.changes)

			code, stdout, stderr := runGolden(t, root, "drift")

			assert.Equal(t, tc.code, code, stdout+stderr)
			for _, want := range tc.stdout {
				assert.Contains(t, stdout, want)
			}
			assert.Contains(t, stderr, tc.stderr)
			assert.NoDirExists(t, filepath.Join(root, "tools", "input", "input"))
		})
	}
}

func TestRefresh(t *testing.T) {
	t.Parallel()
	root := runTree(t, map[string]string{"data/rows.jsonl": "old\n"})

	code, stdout, stderr := runGolden(t, root, "refresh")

	require.Equal(t, 0, code, stdout+stderr)
	assert.Contains(t, stdout, "recorded data/rows.jsonl")
	rows, err := os.ReadFile(filepath.Join(root, "data", "rows.jsonl"))
	require.NoError(t, err)
	assert.Equal(t, "1\n2\n", string(rows))
	meta, err := os.ReadFile(filepath.Join(root, "data", "meta.jsonl"))
	require.NoError(t, err)
	assert.Contains(t, string(meta), "old", "a file that differs only in ignored lines is not written")
}

func TestDriftOnlyAndJSON(t *testing.T) {
	t.Parallel()
	root := runTree(t, map[string]string{"data/rows.jsonl": "old\n"})

	code, stdout, stderr := runGolden(t, root, "drift", "--only", "rows", "--ref", "v2", "--json")

	require.Equal(t, 1, code, stderr)
	var got struct {
		Failed  int `json:"failed"`
		Results []struct {
			State string `json:"state"`
			Path  string `json:"path"`
		} `json:"results"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.Equal(t, 1, got.Failed)
	require.Len(t, got.Results, 2)
	assert.Equal(t, "data/rows.jsonl", got.Results[0].Path)

	code, _, stderr = runGolden(t, root, "drift", "--only", "nope")
	assert.Equal(t, 2, code)
	assert.Contains(t, stderr, "no command")
}
