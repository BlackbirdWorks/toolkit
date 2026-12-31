//go:build unix

package secretscan_test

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
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

var (
	//go:embed testdata/cases.yaml
	casesYAML string
	//go:embed testdata/gitleaks.toml
	gitleaksTOML string
)

// fakeGitleaks reports every line that holds "planted" below the scanned directory ($2).
const fakeGitleaks = `#!/bin/sh
dir=$2
while [ $# -gt 0 ]; do [ "$1" = -r ] && out=$2; shift; done
sep='['
grep -rn planted "$dir" | { while IFS=: read -r file line _; do
  printf '%s{"RuleID":"generic-planted","File":"%s","StartLine":%s}' "$sep" "$file" "$line"; sep=,
done; [ "$sep" = '[' ] && printf '['; printf ']'; } > "$out"
`

func selftest(t *testing.T, cases, config, gitleaks string, extra ...string) (int, string, string) {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "cases.yaml"), []byte(cases), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "gitleaks.toml"), []byte(config), 0o600))
	bin := testhelpers.WriteExec(t, filepath.Join(dir, "gitleaks"), gitleaks)
	var out, errOut bytes.Buffer
	args := append([]string{
		"check", "secrets-selftest", "--config", filepath.Join(dir, "cases.yaml"),
		"--gitleaks-config", filepath.Join(dir, "gitleaks.toml"), "--gitleaks", bin,
	}, extra...)
	code := cli.Main(context.Background(), args, strings.NewReader(""), &out, &errOut,
		func(string) (string, bool) { return "", false }, cli.BuildInfo{})
	return code, out.String(), errOut.String()
}

func TestSelftest(t *testing.T) {
	t.Parallel()

	with := func(old, repl string) string { return strings.Replace(casesYAML, old, repl, 1) }
	tests := []struct {
		name     string
		cases    string
		config   string
		gitleaks string
		code     int
		stdout   []string
		stderr   string
		absent   string
	}{
		{name: "passes", code: 0, stdout: []string{
			"ok   one: 1 finding(s)", "ok   two: 1 finding(s)",
			"ok   rule generic-planted: hit", "ok   placeholder and innocent forms: 0 findings",
		}},
		{
			name: "missed shape",
			code: 1,
			cases: with(
				"file: .github/b.txt\n    content: cGxhbnRlZAo=",
				"file: .github/b.txt\n    content: bm90aGluZwo=",
			),
			stdout: []string{"FAIL two: no finding"},
		},
		{
			name: "innocent form found", cases: with("aGFybWxlc3MK", "cGxhbnRlZAo="), code: 1,
			stdout: []string{"FAIL placeholder and innocent forms: ok/c.txt:1 generic-planted"},
		},
		{
			name: "rule not reached", config: gitleaksTOML + "[[rules]]\nid = \"generic-dead\"\n", code: 1,
			stdout: []string{"FAIL rule generic-dead: no planted shape reaches it"},
		},
		{name: "no clean files", cases: "found: [{name: a, file: f, content: cGxhbnRlZAo=}]\n", code: 0},
		{name: "scanner fails", gitleaks: "#!/bin/sh\necho broke >&2\nexit 1\n", code: 2, stderr: "broke"},
		{name: "no report", gitleaks: "#!/bin/sh\n", code: 2, stderr: "read gitleaks report"},
		{
			name: "bad report", code: 2, stderr: "parse gitleaks report",
			gitleaks: "#!/bin/sh\nwhile [ $# -gt 0 ]; do [ \"$1\" = -r ] && echo no > \"$2\"; shift; done\n",
		},
		{name: "not yaml", cases: "found: [\n", code: 2, stderr: "parse"},
		{name: "empty list", cases: "found: []\n", code: 2, stderr: "no shape"},
		{name: "escaping name", cases: "found: [{name: ../a, file: f}]\n", code: 2, stderr: "relative paths"},
		{
			name:   "duplicate",
			cases:  "found: [{name: a, file: f, content: cGxhbnRlZAo=}, {name: a, file: ./f}]\n",
			code:   2,
			stderr: "twice",
		},
		{
			name: "duplicate across names", code: 2, stderr: "twice",
			cases: "found: [{name: a/b, file: c, content: cGxhbnRlZAo=}, {name: a, file: b/c}]\n",
		},
		{
			name:   "finding of another file",
			code:   1,
			stdout: []string{"FAIL one: no finding", "ok   one/two: 1"},
			cases:  "found: [{name: one, file: a.txt, content: aGFybWxlc3MK}, {name: one/two, file: b.txt, content: cGxhbnRlZAo=}]\n",
		},
		{
			name: "invalid base64", code: 2, stderr: `shape "a": content is not base64`, absent: "not*base64",
			cases: "found: [{name: a, file: f, content: 'not*base64'}]\n",
		},
		{
			name: "invalid base64 in clean", code: 2, stderr: `shape "c": content is not base64`,
			cases: "found: [{name: a, file: f, content: cGxhbnRlZAo=}]\nclean: [{name: c, file: f, content: abc}]\n",
		},
		{
			name:   "empty sample",
			cases:  "found: [{name: a, file: f, content: ''}]\n",
			code:   2,
			stderr: `shape "a": content is empty`,
		},
		{name: "split form", cases: "split: x\nfound: [{name: a, file: f}]\n", code: 2, stderr: "split"},
		{
			name: "extended file", config: "[extend]\npath = 'base.toml'\n" + gitleaksTOML, code: 2,
			stderr: "extend",
		},
		{name: "bad config", config: "[[", code: 2, stderr: "read gitleaks config"},
		{name: "no rule matches", config: "title = 'x'\n", code: 2, stderr: "matches no rule"},
		{name: "bad pattern", cases: with("^generic-", "("), code: 2, stderr: "requireRules"},
		{
			name:   "file and folder clash",
			cases:  "found: [{name: a, file: f, content: cGxhbnRlZAo=}, {name: a, file: f/g, content: cGxhbnRlZAo=}]\n",
			code:   2,
			stderr: "plant",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cases, config, bin := tc.cases, tc.config, tc.gitleaks
			if cases == "" {
				cases = casesYAML
			}
			if config == "" {
				config = gitleaksTOML
			}
			if bin == "" {
				bin = fakeGitleaks
			}

			code, stdout, stderr := selftest(t, cases, config, bin)

			assert.Equal(t, tc.code, code, stderr)
			for _, want := range tc.stdout {
				assert.Contains(t, stdout, want)
			}
			assert.Contains(t, stderr, tc.stderr)
			if tc.absent != "" {
				assert.NotContains(t, stdout+stderr, tc.absent)
			}
		})
	}
}

func TestSelftestJSON(t *testing.T) {
	t.Parallel()

	code, stdout, stderr := selftest(t, casesYAML, gitleaksTOML, fakeGitleaks, "--json")

	require.Equal(t, 0, code, stderr)
	var got struct {
		Failed  int `json:"failed"`
		Results []struct {
			OK bool `json:"ok"`
		} `json:"results"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &got))
	assert.Zero(t, got.Failed)
	assert.Len(t, got.Results, 4)

	code2, stdout2, stderr2 := selftest(t, casesYAML, gitleaksTOML, fakeGitleaks, "--check-gosum")
	require.Equal(t, 0, code2, stderr2)
	assert.Contains(t, stdout2, "go.sum shape check (valid)")
	assert.Contains(t, stdout2, "go.sum shape check (invalid)")
}
