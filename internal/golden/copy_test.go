package golden_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func runGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, string(out))
	return strings.TrimSpace(string(out))
}

func writeCopyFile(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func runGoldenCopy(args ...string) (int, string, string) {
	var stdout, stderr bytes.Buffer
	full := append([]string{"golden", "copy"}, args...)
	code := cli.Main(context.Background(), full, strings.NewReader(""), &stdout, &stderr,
		func(string) (string, bool) { return "", false }, cli.BuildInfo{Version: "test"})
	return code, stdout.String(), stderr.String()
}

func initCopySourceRepo(t *testing.T) (string, string, string) {
	t.Helper()
	src := t.TempDir()
	runGit(t, src, "init")
	runGit(t, src, "config", "user.name", "Test")
	runGit(t, src, "config", "user.email", "test@example.com")

	rawToken := base64.StdEncoding.EncodeToString([]byte("sample_token_value"))
	tokenBytes, err := base64.StdEncoding.DecodeString(rawToken)
	require.NoError(t, err)
	token := string(tokenBytes)

	writeCopyFile(t, src, "suites/bootstrap.yaml", "apiKey: "+token+"\n")
	writeCopyFile(t, src, "suites/nested/spec.yaml", "name: nested\nkey: "+token+"\n")
	runGit(t, src, "add", ".")
	runGit(t, src, "commit", "-m", "init")
	commit := runGit(t, src, "rev-parse", "HEAD")
	return src, commit, rawToken
}

func TestGoldenCopy(t *testing.T) {
	t.Parallel()

	t.Run("copies files, applies base64 replacement, writes manifest, and verifies check mode", func(t *testing.T) {
		t.Parallel()
		src, commit, tokB64 := initCopySourceRepo(t)
		dst := t.TempDir()
		cfgPath := writeCopyFile(t, dst, "copy.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: copied/SOURCE.json",
			"rewritten: every occurrence is __PLACEHOLDER__",
			"replacements:",
			"  - findBase64: " + tokB64,
			"    replace: __PLACEHOLDER__",
			"files:",
			"  - from: bootstrap.yaml",
			"  - from: nested/spec.yaml",
			"    to: renamed/doc.yaml",
		}, "\n")+"\n")

		code, stdout, stderr := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
		require.Equal(t, runtime.ExitOK, code, "stderr=%s", stderr)
		assert.Contains(t, stdout, "copied bootstrap.yaml")
		assert.Contains(t, stdout, "copied renamed/doc.yaml")
		assert.Contains(t, stdout, "manifest copied/SOURCE.json ("+commit+")")

		gotBoot, err := os.ReadFile(filepath.Join(dst, "copied/bootstrap.yaml"))
		require.NoError(t, err)
		assert.Equal(t, "apiKey: __PLACEHOLDER__\n", string(gotBoot))

		gotDoc, err := os.ReadFile(filepath.Join(dst, "copied/renamed/doc.yaml"))
		require.NoError(t, err)
		assert.Equal(t, "name: nested\nkey: __PLACEHOLDER__\n", string(gotDoc))

		sumBoot := sha256.Sum256(gotBoot)
		sumDoc := sha256.Sum256(gotDoc)

		var mf struct {
			Repository string            `json:"repository"`
			Commit     string            `json:"commit"`
			Rewritten  string            `json:"rewritten"`
			Files      map[string]string `json:"files"`
		}
		mfBytes, err := os.ReadFile(filepath.Join(dst, "copied/SOURCE.json"))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(mfBytes, &mf))
		assert.Equal(t, "example/source", mf.Repository)
		assert.Equal(t, commit, mf.Commit)
		assert.Equal(t, "every occurrence is __PLACEHOLDER__", mf.Rewritten)
		assert.Equal(t, map[string]string{
			"bootstrap.yaml":   hex.EncodeToString(sumBoot[:]),
			"renamed/doc.yaml": hex.EncodeToString(sumDoc[:]),
		}, mf.Files)

		// --check passes when up to date with --json output.
		code, checkOut, stderr := runGoldenCopy(
			"--config", cfgPath, "--source", src, "--root", dst, "--check", "--json",
		)
		require.Equal(t, runtime.ExitOK, code, "stderr=%s", stderr)
		var rep struct {
			Failed  int `json:"failed"`
			Results []struct {
				State string `json:"state"`
				Path  string `json:"path"`
			} `json:"results"`
		}
		require.NoError(t, json.Unmarshal([]byte(checkOut), &rep))
		assert.Equal(t, 0, rep.Failed)
		assert.Len(t, rep.Results, 3)

		// --check fails when a copied file drifts or is missing.
		writeCopyFile(t, dst, "copied/bootstrap.yaml", "drifted\n")
		require.NoError(t, os.Remove(filepath.Join(dst, "copied/renamed/doc.yaml")))
		code, driftOut, _ := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst, "--check")
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, driftOut, "FAIL bootstrap.yaml (content differs from source)")
		assert.Contains(t, driftOut, "FAIL renamed/doc.yaml (missing destination file)")
	})

	t.Run("refuses dirty source checkout under sourceSubdir", func(t *testing.T) {
		t.Parallel()
		src, commit, _ := initCopySourceRepo(t)
		writeCopyFile(t, src, "suites/bootstrap.yaml", "dirty: true\n")
		dst := t.TempDir()
		cfgPath := writeCopyFile(t, dst, "copy.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: SOURCE.json",
			"files:",
			"  - from: bootstrap.yaml",
		}, "\n")+"\n")

		code, _, stderr := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stderr, "source files are not those of commit "+commit)
	})

	t.Run("config validation errors exit with usage code", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		cases := []struct {
			name    string
			yaml    string
			wantErr string
		}{
			{
				name:    "unknown field",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nunknown: 1\nfiles:\n  - from: a\n",
				wantErr: "field unknown not found",
			},
			{
				name:    "missing repository",
				yaml:    "targetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n",
				wantErr: "repository is not set",
			},
			{
				name:    "escaping sourceSubdir",
				yaml:    "repository: r\nsourceSubdir: ../out\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n",
				wantErr: "sourceSubdir",
			},
			{
				name:    "escaping targetDir",
				yaml:    "repository: r\ntargetDir: ../d\nmanifest: m.json\nfiles:\n  - from: a\n",
				wantErr: "targetDir",
			},
			{
				name:    "escaping manifest",
				yaml:    "repository: r\ntargetDir: d\nmanifest: ../m.json\nfiles:\n  - from: a\n",
				wantErr: "manifest",
			},
			{
				name:    "empty files",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles: []\n",
				wantErr: "files lists no entries",
			},
			{
				name:    "both find and findBase64",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nreplacements:\n  - find: a\n    findBase64: YQ==\n    replace: b\nfiles:\n  - from: a\n",
				wantErr: "exactly one of find or findBase64",
			},
			{
				name:    "invalid base64",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nreplacements:\n  - findBase64: '%%%'\n    replace: b\nfiles:\n  - from: a\n",
				wantErr: "invalid base64",
			},
			{
				name:    "duplicate destination",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n    to: same\n  - from: b\n    to: same\n",
				wantErr: "duplicate destination path",
			},
			{
				name:    "escaping file from",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: ../a\n",
				wantErr: "from",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dst := t.TempDir()
				cfgPath := writeCopyFile(t, dst, "bad.yaml", tc.yaml)
				code, _, stderr := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
				assert.Equal(t, runtime.ExitUsage, code)
				assert.Contains(t, stderr, tc.wantErr)
			})
		}
	})
}
