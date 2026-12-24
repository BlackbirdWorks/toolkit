package tool_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/ulikunitz/xz"

	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/tool"
)

func makeRT(pathFile string) (*runtime.Runtime, *bytes.Buffer) {
	var stdout bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &bytes.Buffer{},
		LookupEnv: func(k string) (string, bool) {
			if k == "GITHUB_PATH" {
				return pathFile, pathFile != ""
			}
			return "", false
		},
	}
	return rt, &stdout
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func makeTarGz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	for name, body := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}))
		_, err := tw.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gzw.Close())
	return buf.Bytes()
}

func makeTarXz(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	xzw, err := xz.NewWriter(&buf)
	require.NoError(t, err)
	tw := tar.NewWriter(xzw)
	for name, body := range files {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o644,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}))
		_, wErr := tw.Write([]byte(body))
		require.NoError(t, wErr)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, xzw.Close())
	return buf.Bytes()
}

func TestToolInstall(t *testing.T) {
	t.Parallel()

	gzBytes := makeTarGz(t, map[string]string{"sub/dir/mytool": "#!/bin/sh\necho ok\n"})
	gzSum := sha256Hex(gzBytes)

	xzBytes := makeTarXz(t, map[string]string{"zig-0.15/zig": "zigbin", "zig-0.15/lib/std.zig": "std"})
	xzSum := sha256Hex(xzBytes)

	evilBytes := makeTarGz(t, map[string]string{"../escape": "bad"})
	evilSum := sha256Hex(evilBytes)

	missingBinBytes := makeTarGz(t, map[string]string{"other": "x"})
	missingBinSum := sha256Hex(missingBinBytes)

	checksums := fmt.Sprintf("%s  mytool-1.0.0.tar.gz\n", gzSum)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mytool-1.0.0.tar.gz":
			_, _ = w.Write(gzBytes)
		case "/checksums.txt":
			_, _ = w.Write([]byte(checksums))
		case "/zig-0.15.tar.xz":
			_, _ = w.Write(xzBytes)
		case "/evil.tar.gz":
			_, _ = w.Write(evilBytes)
		case "/nobin.tar.gz":
			_, _ = w.Write(missingBinBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "Taskfile.yml"), []byte("vars:\n  MYTOOL_VERSION: 1.0.0\n"), 0o600))
	manifest := filepath.Join(dir, "tools.yaml")
	manifestYAML := fmt.Sprintf(`
tools:
  mytool:
    version_file: Taskfile.yml
    version_regex: 'MYTOOL_VERSION:\s*(\S+)'
    url: %s/mytool-{version}.tar.gz
    checksums_url: %s/checksums.txt
    binary: mytool
  zig:
    version: "0.15"
    url: %s/zig-{version}.tar.xz
    sha256: %s
    binary: zig
    tree: true
    strip_components: 1
  badhash:
    version: "1.0.0"
    url: %s/mytool-{version}.tar.gz
    sha256: "0000000000000000000000000000000000000000000000000000000000000000"
    binary: mytool
  nohash:
    version: "1.0.0"
    url: %s/mytool-{version}.tar.gz
    binary: mytool
  evil:
    version: "1.0.0"
    url: %s/evil.tar.gz
    sha256: %s
    binary: escape
  nobin:
    version: "1.0.0"
    url: %s/nobin.tar.gz
    sha256: %s
    binary: missing
groups:
  bundle: [mytool, zig]
`, srv.URL, srv.URL, srv.URL, xzSum, srv.URL, srv.URL, srv.URL, evilSum, srv.URL, missingBinSum)
	require.NoError(t, os.WriteFile(manifest, []byte(manifestYAML), 0o600))

	t.Run("installs group with checksums_url version_file tar.gz and tar.xz tree symlink", func(t *testing.T) {
		t.Parallel()
		dest := filepath.Join(t.TempDir(), "bin")
		pathFile := filepath.Join(t.TempDir(), "gh.path")
		rt, stdout := makeRT(pathFile)
		err := (&tool.InstallCmd{Manifest: manifest, Groups: []string{"bundle"}, Dest: dest, Retries: 2}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "mytool 1.0.0: verified")
		assert.Contains(t, stdout.String(), "zig 0.15: verified")

		info, sErr := os.Stat(filepath.Join(dest, "mytool"))
		require.NoError(t, sErr)
		assert.NotZero(t, info.Mode()&0o111)

		target, lErr := os.Readlink(filepath.Join(dest, "zig"))
		require.NoError(t, lErr)
		assert.Contains(t, target, "zig")
		_, sErr = os.Stat(filepath.Join(dest, ".trees/zig/lib/std.zig"))
		assert.NoError(t, sErr)

		pf, rErr := os.ReadFile(pathFile)
		require.NoError(t, rErr)
		assert.Contains(t, string(pf), dest)
	})

	cases := []struct {
		name    string
		names   []string
		groups  []string
		wantSub string
	}{
		{name: "bad hash fails", names: []string{"badhash"}, wantSub: "sha256 mismatch"},
		{name: "missing hash refused", names: []string{"nohash"}, wantSub: "without sha256"},
		{name: "path traversal rejected", names: []string{"evil"}, wantSub: "unsafe archive path"},
		{name: "missing binary fails", names: []string{"nobin"}, wantSub: "not found in archive"},
		{name: "unknown tool lists known", names: []string{"nope"}, wantSub: "known tools"},
		{name: "unknown group lists known", groups: []string{"nogroup"}, wantSub: "known groups"},
		{name: "no selection fails", wantSub: "specify at least one"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt, _ := makeRT("")
			err := (&tool.InstallCmd{
				Manifest: manifest,
				Names:    tc.names,
				Groups:   tc.groups,
				Dest:     filepath.Join(t.TempDir(), "bin"),
			}).Run(rt)
			require.ErrorContains(t, err, tc.wantSub)
		})
	}
}
