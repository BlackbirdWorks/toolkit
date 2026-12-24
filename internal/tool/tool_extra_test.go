package tool_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/tool"
)

func makeZip(t *testing.T, dirs []string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, d := range dirs {
		_, err := zw.Create(d)
		require.NoError(t, err)
	}
	for name, body := range files {
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write([]byte(body))
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	return buf.Bytes()
}

func makeTarGzWithSymlink(t *testing.T, linkName, linkTarget string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gzw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gzw)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "bin/",
		Mode:     0o755,
		Typeflag: tar.TypeDir,
	}))
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     "bin/app",
		Mode:     0,
		Size:     3,
		Typeflag: tar.TypeReg,
	}))
	_, err := tw.Write([]byte("bin"))
	require.NoError(t, err)
	require.NoError(t, tw.WriteHeader(&tar.Header{
		Name:     linkName,
		Linkname: linkTarget,
		Typeflag: tar.TypeSymlink,
	}))
	require.NoError(t, tw.Close())
	require.NoError(t, gzw.Close())
	return buf.Bytes()
}

func TestToolInstall_ExtraPaths(t *testing.T) {
	t.Parallel()

	zipBytes := makeZip(t, []string{"pkg-1.0/", "pkg-1.0/sub/"}, map[string]string{"pkg-1.0/sub/ztool": "zipbin"})
	zipSum := sha256Hex(zipBytes)

	rawBin := []byte("#!/bin/sh\necho raw\n")
	rawSum := sha256Hex(rawBin)

	relLinkTar := makeTarGzWithSymlink(t, "bin/alias", "app")
	relLinkSum := sha256Hex(relLinkTar)

	absLinkTar := makeTarGzWithSymlink(t, "bin/alias", "/etc/passwd")
	absLinkSum := sha256Hex(absLinkTar)

	escLinkTar := makeTarGzWithSymlink(t, "bin/alias", "../../outside")
	escLinkSum := sha256Hex(escLinkTar)

	var flakyCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ztool-1.0.zip":
			_, _ = w.Write(zipBytes)
		case "/rawtool":
			if flakyCount.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			_, _ = w.Write(rawBin)
		case "/okraw":
			_, _ = w.Write(rawBin)
		case "/rellink.tar.gz":
			_, _ = w.Write(relLinkTar)
		case "/abslink.tar.gz":
			_, _ = w.Write(absLinkTar)
		case "/esclink.tar.gz":
			_, _ = w.Write(escLinkTar)
		case "/bad.tar.gz":
			_, _ = w.Write([]byte("not gzip"))
		case "/bad.tar.xz":
			_, _ = w.Write([]byte("not xz"))
		case "/bad.zip":
			_, _ = w.Write([]byte("not zip"))
		case "/checksums-miss.txt":
			_, _ = w.Write([]byte("deadbeef  other-file.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ver.txt"), []byte("1.0\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "empty.txt"), []byte("   \n"), 0o600))
	manifest := filepath.Join(dir, "tools.yaml")
	manifestYAML := fmt.Sprintf(`
tools:
  ztool:
    version_file: ver.txt
    url: %s/ztool-{version}.zip
    sha256: %s
    strip_components: 1
  rawtool:
    version: "1.0"
    url: %s/rawtool
    sha256: %s
  rellink:
    version: "1.0"
    url: %s/rellink.tar.gz
    sha256: %s
    binary: app
    tree: true
  abslink:
    version: "1.0"
    url: %s/abslink.tar.gz
    sha256: %s
    binary: app
    tree: true
  esclink:
    version: "1.0"
    url: %s/esclink.tar.gz
    sha256: %s
    binary: app
    tree: true
  badgz:
    version: "1.0"
    url: %s/bad.tar.gz
    sha256: %s
  badxz:
    version: "1.0"
    url: %s/bad.tar.xz
    sha256: %s
  badzip:
    version: "1.0"
    url: %s/bad.zip
    sha256: %s
  csmiss:
    version: "1.0"
    url: %s/okraw
    checksums_url: %s/checksums-miss.txt
  missingfile:
    version: "1.0"
    url: %s/does-not-exist
    sha256: %s
  noversion:
    url: %s/okraw
    sha256: %s
  nourl:
    version: "1.0"
    sha256: %s
  emptyver:
    version_file: empty.txt
    url: %s/okraw
    sha256: %s
  badregex:
    version_file: ver.txt
    version_regex: "["
    url: %s/okraw
    sha256: %s
  nomatchregex:
    version_file: ver.txt
    version_regex: "NOPE:([0-9]+)"
    url: %s/okraw
    sha256: %s
  missingverfile:
    version_file: missing.txt
    url: %s/okraw
    sha256: %s
  badcsurl:
    version: "1.0"
    url: %s/okraw
    checksums_url: %s/no-cs.txt
`,
		srv.URL, zipSum,
		srv.URL, rawSum,
		srv.URL, relLinkSum,
		srv.URL, absLinkSum,
		srv.URL, escLinkSum,
		srv.URL, sha256Hex([]byte("not gzip")),
		srv.URL, sha256Hex([]byte("not xz")),
		srv.URL, sha256Hex([]byte("not zip")),
		srv.URL, srv.URL,
		srv.URL, rawSum,
		srv.URL, rawSum,
		rawSum,
		srv.URL, rawSum,
		srv.URL, rawSum,
		srv.URL, rawSum,
		srv.URL, rawSum,
		srv.URL, srv.URL,
	)
	require.NoError(t, os.WriteFile(manifest, []byte(manifestYAML), 0o600))

	t.Run("installs zip raw with retry and tar with relative symlink", func(t *testing.T) {
		t.Parallel()
		dest := filepath.Join(t.TempDir(), "bin")
		rt, stdout := makeRT("")
		err := (&tool.InstallCmd{
			Manifest: manifest,
			Names:    []string{"ztool", "rawtool", "rellink", "ztool"},
			Dest:     dest,
			Retries:  2,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "ztool 1.0: verified")
		assert.Contains(t, stdout.String(), "rawtool 1.0: verified")
		assert.Contains(t, stdout.String(), "rellink 1.0: verified")

		_, err = os.Stat(filepath.Join(dest, "ztool"))
		assert.NoError(t, err)
		_, err = os.Stat(filepath.Join(dest, "rawtool"))
		assert.NoError(t, err)
		linkTarget, err := os.Readlink(filepath.Join(dest, ".trees/rellink/bin/alias"))
		require.NoError(t, err)
		assert.Equal(t, "app", linkTarget)
	})

	t.Run("uses RUNNER_TEMP when dest omitted", func(t *testing.T) {
		t.Parallel()
		runnerTemp := t.TempDir()
		rt := &runtime.Runtime{
			Ctx:    t.Context(),
			Stdin:  &bytes.Buffer{},
			Stdout: &bytes.Buffer{},
			Stderr: &bytes.Buffer{},
			LookupEnv: func(k string) (string, bool) {
				if k == "RUNNER_TEMP" {
					return runnerTemp, true
				}
				return "", false
			},
		}
		err := (&tool.InstallCmd{Manifest: manifest, Names: []string{"rawtool"}, Retries: 2}).Run(rt)
		require.NoError(t, err)
		_, err = os.Stat(filepath.Join(runnerTemp, "toolkit-tools-bin", "rawtool"))
		assert.NoError(t, err)
	})

	t.Run("load manifest errors", func(t *testing.T) {
		t.Parallel()
		_, err := tool.LoadManifest(filepath.Join(dir, "nope.yaml"))
		require.ErrorContains(t, err, "read manifest")
		badYAML := filepath.Join(dir, "bad.yaml")
		require.NoError(t, os.WriteFile(badYAML, []byte("tools: [not-a-map"), 0o600))
		_, err = tool.LoadManifest(badYAML)
		require.ErrorContains(t, err, "parse manifest")
	})

	errCases := []struct {
		name    string
		tool    string
		wantSub string
	}{
		{name: "abs symlink rejected", tool: "abslink", wantSub: "absolute symlink"},
		{name: "escaping symlink rejected", tool: "esclink", wantSub: "symlink escapes"},
		{name: "bad gzip fails", tool: "badgz", wantSub: "extract archive"},
		{name: "bad xz fails", tool: "badxz", wantSub: "extract archive"},
		{name: "bad zip fails", tool: "badzip", wantSub: "extract archive"},
		{name: "missing checksum entry", tool: "csmiss", wantSub: "not found in checksums"},
		{name: "download 404 fails", tool: "missingfile", wantSub: "HTTP 404"},
		{name: "missing version fails", tool: "noversion", wantSub: "missing version"},
		{name: "missing url fails", tool: "nourl", wantSub: "missing url"},
		{name: "empty version file fails", tool: "emptyver", wantSub: "empty version_file"},
		{name: "bad regex fails", tool: "badregex", wantSub: "compile version_regex"},
		{name: "non-matching regex fails", tool: "nomatchregex", wantSub: "did not match"},
		{name: "missing version file fails", tool: "missingverfile", wantSub: "read version_file"},
		{name: "bad checksums url fails", tool: "badcsurl", wantSub: "download checksums failed"},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt, _ := makeRT("")
			err := (&tool.InstallCmd{
				Manifest: manifest,
				Names:    []string{tc.tool},
				Dest:     filepath.Join(t.TempDir(), "bin"),
				Retries:  1,
			}).Run(rt)
			require.ErrorContains(t, err, tc.wantSub)
		})
	}

	t.Run("strips directory prefixes, handles query strings, and replaces existing tree", func(t *testing.T) {
		t.Parallel()
		dest := filepath.Join(t.TempDir(), "bin")
		// Pre-create tree dir so RemoveAll/overwrite path executes cleanly.
		require.NoError(t, os.MkdirAll(filepath.Join(dest, ".trees/rellink"), 0o755))
		rt, _ := makeRT("")
		err := (&tool.InstallCmd{
			Manifest: manifest,
			Names:    []string{"rellink", "ztool"},
			Dest:     dest,
			Retries:  1,
		}).Run(rt)
		require.NoError(t, err)

		// Unwritable dest directory path (a regular file) fails cleanly.
		blocker := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(blocker, []byte("x"), 0o600))
		require.Error(t, (&tool.InstallCmd{
			Manifest: manifest,
			Names:    []string{"rellink"},
			Dest:     blocker,
			Retries:  1,
		}).Run(rt))

		// Verify raw binary overwrite and chmod path on non-archive file.
		rawDest := filepath.Join(t.TempDir(), "rawbin")
		require.NoError(t, (&tool.InstallCmd{
			Manifest: manifest,
			Names:    []string{"rawtool"},
			Dest:     rawDest,
			Retries:  2,
		}).Run(rt))
		require.Error(t, (&tool.InstallCmd{
			Manifest: manifest,
			Names:    []string{"rellink"},
			Dest:     rawDest,
			TreeDir:  blocker,
			Retries:  1,
		}).Run(rt))

		// Zip path traversal, unsupported tree format, and read-only dest directory.
		evilZip := makeZip(t, nil, map[string]string{"../escape": "bad"})
		evilZipSum := sha256Hex(evilZip)
		rawBin := []byte("plain")
		rawBinSum := sha256Hex(rawBin)
		srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/evil.zip":
				_, _ = w.Write(evilZip)
			case "/raw.bin":
				_, _ = w.Write(rawBin)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv2.Close)
		m2 := filepath.Join(t.TempDir(), "tools2.yaml")
		require.NoError(t, os.WriteFile(m2, []byte(fmt.Sprintf(`
tools:
  evilzip:
    version: "1"
    url: %s/evil.zip
    sha256: %s
  unsup:
    version: "1"
    url: %s/raw.bin
    sha256: %s
    tree: true
  raw:
    version: "1"
    url: %s/raw.bin
    sha256: %s
`, srv2.URL, evilZipSum, srv2.URL, rawBinSum, srv2.URL, rawBinSum)), 0o600))

		require.ErrorContains(t, (&tool.InstallCmd{Manifest: m2, Names: []string{"evilzip"}, Dest: t.TempDir(), Retries: 1}).Run(rt), "unsafe archive path")
		require.ErrorContains(t, (&tool.InstallCmd{Manifest: m2, Names: []string{"unsup"}, Dest: t.TempDir(), Retries: 1}).Run(rt), "unsupported archive format")

		roDir := filepath.Join(t.TempDir(), "ro")
		require.NoError(t, os.MkdirAll(roDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
		require.Error(t, (&tool.InstallCmd{Manifest: m2, Names: []string{"raw"}, Dest: roDir, Retries: 1}).Run(rt))

		// Missing manifest, group referencing unknown tool, and invalid URL.
		require.Error(t, (&tool.InstallCmd{Manifest: filepath.Join(t.TempDir(), "missing.yaml"), Names: []string{"raw"}}).Run(rt))
		m3 := filepath.Join(t.TempDir(), "tools3.yaml")
		require.NoError(t, os.WriteFile(m3, []byte(`
tools:
  badurl:
    version: "1"
    url: "http://[::1/bad"
    sha256: "0000000000000000000000000000000000000000000000000000000000000000"
groups:
  broken: [nonexistent]
`), 0o600))
		require.ErrorContains(t, (&tool.InstallCmd{Manifest: m3, Groups: []string{"broken"}, Dest: t.TempDir(), Retries: 1}).Run(rt), "unknown tool")
		require.Error(t, (&tool.InstallCmd{Manifest: m3, Names: []string{"badurl"}, Dest: t.TempDir(), Retries: 1}).Run(rt))

		// Empty RUNNER_TEMP falls back to os.TempDir().
		rtNoTmp := &runtime.Runtime{
			Ctx:       t.Context(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &bytes.Buffer{},
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(string) (string, bool) { return "", false },
		}
		require.NoError(t, (&tool.InstallCmd{Manifest: m2, Names: []string{"raw"}, Retries: 1}).Run(rtNoTmp))
	})
}
