//go:build unix

package rust_test

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/blackbirdworks/toolkit/internal/cli"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

// echoCargo prints its arguments and its stdin, writes to stderr and ends as the last argument says.
const echoCargo = `#!/bin/sh
printf '<%s>' "$@"
cat
echo "from cargo" >&2
for last; do :; done
case "$last" in
--fail) exit 101 ;;
--killed) kill -KILL $$ ;;
esac
`

func TestAuditableRun(t *testing.T) {
	t.Parallel()

	stub := testhelpers.WriteExec(t, filepath.Join(t.TempDir(), "cargo"), echoCargo)
	const link, sub = "toolkit-cargo-auditable", "toolkit"
	tests := []struct {
		name    string
		argv0   string
		cargo   string
		args    []string
		code    int
		stdout  string
		stderr  string
		errText string
	}{
		{
			name:  "as the tool of a release tool",
			argv0: link,
			args:  []string{"zigbuild", "--target=t", "--release", "-p", "a b", "--", "-C", "--", "--help"},
			stdout: "<auditable><zigbuild><--target=t><--release><-p><a b><--><-C><--><--help>" +
				"input",
			stderr: "from cargo\n",
		},
		{
			name:   "as a subcommand",
			argv0:  sub,
			args:   []string{"rust", "auditable", "build", "--version", "-h"},
			stdout: "<auditable><build><--version><-h>input",
			stderr: "from cargo\n",
		},
		{
			name:   "as a subcommand with a separator",
			argv0:  sub,
			args:   []string{"rust", "auditable", "--", "build", "--", "x"},
			stdout: "<auditable><build><--><x>input",
			stderr: "from cargo\n",
		},
		{
			name:   "exit status of cargo",
			argv0:  link,
			args:   []string{"build", "--fail"},
			code:   101,
			stdout: "<auditable><build><--fail>input",
			stderr: "from cargo\n",
		},
		{
			name:   "cargo killed by a signal",
			argv0:  link,
			args:   []string{"build", "--killed"},
			code:   137,
			stdout: "<auditable><build><--killed>input",
			stderr: "from cargo\n",
		},
		{name: "no arguments", argv0: link, code: 2, errText: "no cargo subcommand"},
		{name: "help is no subcommand", argv0: link, args: []string{"--help"}, code: 2, errText: `got "--help"`},
		{
			name:    "cargo cannot start",
			argv0:   link,
			cargo:   "/does/not/exist/s3cret",
			args:    []string{"build"},
			code:    1,
			errText: "run cargo",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cargo := tt.cargo
			if cargo == "" {
				cargo = stub
			}
			env := func(key string) (string, bool) {
				if key == "CARGO" {
					return cargo, true
				}
				return "", false
			}
			var out, errOut bytes.Buffer
			code := cli.Main(context.Background(), cli.ResolveArgv0(tt.argv0, tt.args),
				strings.NewReader("input"), &out, &errOut, env, cli.BuildInfo{})

			assert.Equal(t, tt.code, code)
			assert.Equal(t, tt.stdout, out.String())
			if tt.errText == "" {
				assert.Equal(t, tt.stderr, errOut.String())
				return
			}
			assert.Contains(t, errOut.String(), tt.errText)
			assert.NotContains(t, errOut.String(), "s3cret")
		})
	}
}
