package release_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func TestVerifyImagesCmd_ToolOutput(t *testing.T) {
	t.Parallel()
	const ref = "example.com/a@sha256:1"
	index := `echo '{"manifests":[{"platform":{"os":"linux","architecture":"amd64"}}]}'`

	tests := []struct {
		name    string
		cosign  string
		gh      string
		want    []string
		wantNot string
	}{
		{
			name:    "legacy workflow command is broken up",
			cosign:  "echo '##[stop-commands]x' >&2; exit 1",
			gh:      "exit 0",
			want:    []string{"cosign: ## [stop-commands]x\n"},
			wantNot: "##[",
		},
		{
			name:   "cosign message before annotation",
			cosign: "echo payload; echo 'certificate identity mismatch' >&2; exit 1",
			gh:     "exit 0",
			want: []string{
				"cosign: certificate identity mismatch\n::error::no valid cosign signature for " + ref,
			},
			wantNot: "payload",
		},
		{
			name:   "gh message",
			cosign: "exit 0",
			gh:     "echo 'no attestations found' >&2; exit 1",
			want: []string{
				"gh: no attestations found\n::error::no valid provenance attestation for " + ref,
			},
		},
		{
			name:    "long output keeps the end and no workflow command",
			cosign:  "echo FIRST >&2; printf '%9000s\\n' x >&2; echo '::stop-commands::x' >&2; exit 1",
			gh:      "exit 0",
			want:    []string{"cosign: ::stop-commands::x\n"},
			wantNot: "FIRST",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tool := func(name, body string) string {
				path := filepath.Join(dir, name)
				testhelpers.WriteExec(t, path, "#!/usr/bin/env bash\n"+body+"\n")
				return path
			}
			rt, _, stderr := makeRT(`[{"name":"example.com/a","digest":"sha256:1"}]`, "", "")

			err := (&release.VerifyImagesCmd{
				Repo: "o/r", Identity: "i", Issuer: "s", SourceDigest: "abc", Platforms: []string{"linux/amd64"},
				Cosign: tool("cosign", tt.cosign), GH: tool("gh", tt.gh), Docker: tool("docker", index),
			}).Run(rt)

			require.ErrorContains(t, err, "image verification failed")
			for _, want := range tt.want {
				assert.Contains(t, stderr.String(), want)
			}
			if tt.wantNot != "" {
				assert.NotContains(t, stderr.String(), tt.wantNot)
			}
			for _, line := range strings.Split(stderr.String(), "\n") {
				assert.False(t, strings.HasPrefix(line, "::stop-commands"), line)
			}
			assert.Less(t, stderr.Len(), 5000)
		})
	}
}

func TestVerifyImagesCmd_ToolNotStarted(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		tool string
		want string
	}{
		{
			name: "missing path is not echoed",
			tool: "/nonexistent/hidden-value",
			want: "cosign: fork/exec: no such file",
		},
		{name: "missing name is not echoed", tool: "hidden-value", want: "cosign: exec: executable file not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rt, _, stderr := makeRT(`[{"name":"example.com/a","digest":"sha256:1"}]`, "", "")

			err := (&release.VerifyImagesCmd{
				Repo: "o/r", Identity: "i", Issuer: "s", SourceDigest: "abc",
				Cosign: tt.tool, GH: tt.tool, Docker: tt.tool,
			}).Run(rt)

			require.ErrorContains(t, err, "image verification failed")
			assert.Contains(t, stderr.String(), tt.want)
			assert.NotContains(t, stderr.String(), "hidden-value")
		})
	}
}
