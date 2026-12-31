package golden_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
	"github.com/blackbirdworks/toolkit/internal/golden"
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

// onceStaged is a context that calls then, and returns its result, from the moment files files match pattern.
type onceStaged struct {
	context.Context
	pattern string
	files   int
	then    func() error
}

func (c onceStaged) Err() error {
	if staged, _ := filepath.Glob(c.pattern); len(staged) >= max(c.files, 1) {
		return c.then()
	}
	return c.Context.Err()
}

func cancel() error { return context.Canceled }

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

	writeCopyFile(t, src, "suites/z.yaml", "order: first\nkey: "+token+"\n")
	writeCopyFile(t, src, "suites/bootstrap.yaml", "apiKey: "+token+"\n")
	writeCopyFile(t, src, "suites/nested/spec.yaml", "name: nested\nkey: "+token+"\n")
	writeCopyFile(t, src, ".gitignore", "suites/ignored.yaml\n")
	runGit(t, src, "add", ".")
	runGit(t, src, "commit", "-m", "init")
	commit := runGit(t, src, "rev-parse", "HEAD")
	return src, commit, rawToken
}

// writerFunc is a stdout that runs a check on each write.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestGoldenCopy(t *testing.T) {
	t.Parallel()

	t.Run("nothing is printed before every file is in place, and a failed print is an error", func(t *testing.T) {
		t.Parallel()
		src, commit, _ := initCopySourceRepo(t)
		dst := t.TempDir()
		cfgPath := writeCopyFile(t, dst, "copy.yaml", "repository: example/source\nsourceSubdir: suites\n"+
			"targetDir: copied\nmanifest: copied/SOURCE.json\nfiles:\n  - from: z.yaml\n  - from: bootstrap.yaml\n")

		writes := 0
		stdout := writerFunc(func([]byte) (int, error) {
			writes++
			staged, err := filepath.Glob(filepath.Join(dst, "copied", ".tk-*.tmp"))
			assert.NoError(t, err)
			assert.Empty(t, staged)
			assert.FileExists(t, filepath.Join(dst, "copied/bootstrap.yaml"))
			manifest, err := os.ReadFile(filepath.Join(dst, "copied/SOURCE.json"))
			assert.NoError(t, err)
			assert.Contains(t, string(manifest), commit)
			return 0, io.ErrClosedPipe
		})
		var stderr bytes.Buffer
		code := cli.Main(t.Context(),
			[]string{"golden", "copy", "--config", cfgPath, "--source", src, "--root", dst},
			strings.NewReader(""), stdout, &stderr,
			func(string) (string, bool) { return "", false }, cli.BuildInfo{Version: "test"})

		assert.Equal(t, runtime.ExitFailure, code)
		assert.Positive(t, writes)
		assert.Contains(t, stderr.String(), "write report: io: read/write on closed pipe")
	})

	t.Run(
		"copies in config order, applies replacements, writes 0644 files, and verifies check mode",
		func(t *testing.T) {
			t.Parallel()
			src, commit, tokB64 := initCopySourceRepo(t)
			// Dirty file outside sourceSubdir must be allowed.
			writeCopyFile(t, src, "README.md", "unrelated edit\n")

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
				"  - find: first",
				"    replace: 1st",
				"files:",
				"  - from: z.yaml",
				"  - from: bootstrap.yaml",
				"  - from: nested/spec.yaml",
				"    to: renamed/doc.yaml",
			}, "\n")+"\n")

			code, stdout, stderr := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
			require.Equal(t, runtime.ExitOK, code, "stderr=%s", stderr)
			assert.Contains(t, stdout, "copied z.yaml")
			assert.Contains(t, stdout, "copied bootstrap.yaml")
			assert.Contains(t, stdout, "copied renamed/doc.yaml")
			assert.Contains(t, stdout, "manifest copied/SOURCE.json ("+commit+")")

			gotZ, err := os.ReadFile(filepath.Join(dst, "copied/z.yaml"))
			require.NoError(t, err)
			assert.Equal(t, "order: 1st\nkey: __PLACEHOLDER__\n", string(gotZ))
			if goruntime.GOOS != "windows" {
				info, sErr := os.Stat(filepath.Join(dst, "copied/z.yaml"))
				require.NoError(t, sErr)
				assert.Equal(t, os.FileMode(0o644), info.Mode().Perm())
			}

			gotBoot, err := os.ReadFile(filepath.Join(dst, "copied/bootstrap.yaml"))
			require.NoError(t, err)
			assert.Equal(t, "apiKey: __PLACEHOLDER__\n", string(gotBoot))

			gotDoc, err := os.ReadFile(filepath.Join(dst, "copied/renamed/doc.yaml"))
			require.NoError(t, err)
			assert.Equal(t, "name: nested\nkey: __PLACEHOLDER__\n", string(gotDoc))

			sumZ := sha256.Sum256(gotZ)
			sumBoot := sha256.Sum256(gotBoot)
			sumDoc := sha256.Sum256(gotDoc)

			// Verify raw SOURCE.json preserves non-sorted config order (z.yaml before bootstrap.yaml before renamed/doc.yaml).
			mfBytes, err := os.ReadFile(filepath.Join(dst, "copied/SOURCE.json"))
			require.NoError(t, err)
			mfText := string(mfBytes)
			idxZ := strings.Index(mfText, `"z.yaml"`)
			idxB := strings.Index(mfText, `"bootstrap.yaml"`)
			idxR := strings.Index(mfText, `"renamed/doc.yaml"`)
			require.Greater(t, idxZ, 0)
			assert.Less(t, idxZ, idxB)
			assert.Less(t, idxB, idxR)

			var mf struct {
				Repository string            `json:"repository"`
				Commit     string            `json:"commit"`
				Rewritten  string            `json:"rewritten"`
				Files      map[string]string `json:"files"`
			}
			require.NoError(t, json.Unmarshal(mfBytes, &mf))
			assert.Equal(t, "example/source", mf.Repository)
			assert.Equal(t, commit, mf.Commit)
			assert.Equal(t, "every occurrence is __PLACEHOLDER__", mf.Rewritten)
			assert.Equal(t, map[string]string{
				"z.yaml":           hex.EncodeToString(sumZ[:]),
				"bootstrap.yaml":   hex.EncodeToString(sumBoot[:]),
				"renamed/doc.yaml": hex.EncodeToString(sumDoc[:]),
			}, mf.Files)

			// --json in write mode emits structured report.
			dstJSON := t.TempDir()
			code, writeJSON, stderr := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dstJSON, "--json")
			require.Equal(t, runtime.ExitOK, code, "stderr=%s", stderr)
			var writeRep struct {
				Failed  int `json:"failed"`
				Results []struct {
					State string `json:"state"`
				} `json:"results"`
			}
			require.NoError(t, json.Unmarshal([]byte(writeJSON), &writeRep))
			assert.Equal(t, 0, writeRep.Failed)
			assert.Len(t, writeRep.Results, 4)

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
			assert.Len(t, rep.Results, 4)

			// --check fails when a copied file drifts or is missing.
			writeCopyFile(t, dst, "copied/bootstrap.yaml", "drifted\n")
			require.NoError(t, os.Remove(filepath.Join(dst, "copied/renamed/doc.yaml")))
			code, driftOut, _ := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst, "--check")
			assert.Equal(t, runtime.ExitFailure, code)
			assert.Contains(t, driftOut, "FAIL bootstrap.yaml (content differs from source)")
			assert.Contains(t, driftOut, "FAIL renamed/doc.yaml (missing destination file)")
		})

	t.Run("source may be a folder below the top of the checkout", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		// A tracked file at the same path from the top must not vouch for an ignored one below --source.
		writeCopyFile(t, src, "ignored.yaml", "tracked: at the top\n")
		runGit(t, src, "add", "ignored.yaml")
		runGit(t, src, "commit", "-m", "top")
		commit := runGit(t, src, "rev-parse", "HEAD")
		writeCopyFile(t, src, "suites/ignored.yaml", "secret: nope\n")
		sub := filepath.Join(src, "suites")

		dst := t.TempDir()
		cfg := func(name, from string) string {
			return writeCopyFile(t, dst, name, strings.Join([]string{
				"repository: example/source",
				"targetDir: copied",
				"manifest: SOURCE.json",
				"files:",
				"  - from: " + from,
			}, "\n")+"\n")
		}

		code, stdout, stderr := runGoldenCopy(
			"--config",
			cfg("ok.yaml", "nested/spec.yaml"),
			"--source",
			sub,
			"--root",
			dst,
		)
		require.Equal(t, runtime.ExitOK, code, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "manifest SOURCE.json ("+commit+")")
		assert.FileExists(t, filepath.Join(dst, "copied/nested/spec.yaml"))

		code, stdout, _ = runGoldenCopy("--config", cfg("bad.yaml", "ignored.yaml"), "--source", sub, "--root", dst)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "not a tracked regular file")
		assert.NoFileExists(t, filepath.Join(dst, "copied/ignored.yaml"))
	})

	t.Run("a written file has the mode git records for its source", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		script := writeCopyFile(t, src, "suites/run.sh", "#!/bin/sh\n")
		require.NoError(t, os.Chmod(script, 0o755))
		runGit(t, src, "add", "suites/run.sh")
		runGit(t, src, "update-index", "--chmod=+x", "suites/run.sh")
		runGit(t, src, "commit", "-m", "script")

		dst := t.TempDir()
		// The mode of an existing destination does not survive: the source decides.
		writeCopyFile(t, dst, "copied/bootstrap.yaml", "old\n")
		cfgPath := writeCopyFile(t, dst, "copy.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: SOURCE.json",
			"files:",
			"  - from: run.sh",
			"  - from: bootstrap.yaml",
		}, "\n")+"\n")
		code, _, stderr := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
		require.Equal(t, runtime.ExitOK, code, "stderr=%s", stderr)

		for name, want := range map[string]os.FileMode{
			"copied/run.sh":         0o755,
			"copied/bootstrap.yaml": 0o644,
			"SOURCE.json":           0o644,
		} {
			info, err := os.Stat(filepath.Join(dst, name))
			require.NoError(t, err)
			if goruntime.GOOS == "windows" {
				// Windows keeps only the read-only bit.
				assert.NotZero(t, info.Mode().Perm()&0o200, name)
				continue
			}
			assert.Equal(t, want, info.Mode().Perm(), name)
		}
	})

	t.Run("a failed or cancelled write leaves the destination as it was", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		const config = "repository: example/source\nsourceSubdir: suites\ntargetDir: copied\n" +
			"manifest: copied/SOURCE.json\nfiles:\n  - from: z.yaml\n  - from: bootstrap.yaml\n  - from: nested/spec.yaml\n"

		cases := []struct {
			name    string
			blocked bool // the destination of the second file is a folder
			ctx     func(t *testing.T, dst string) context.Context
			wantOut string
			wantErr string
		}{
			{
				name:    "second file cannot be written",
				blocked: true,
				ctx:     func(t *testing.T, _ string) context.Context { return t.Context() },
				wantOut: "FAIL bootstrap.yaml (write: destination copied/bootstrap.yaml is not a regular file)",
				wantErr: "1 golden copy check(s) failed",
			},
			{
				name: "cancelled after the first file is staged",
				ctx: func(t *testing.T, dst string) context.Context {
					pattern := filepath.Join(dst, "copied", ".tk-*.tmp")
					return onceStaged{Context: t.Context(), pattern: pattern, then: cancel}
				},
				wantErr: "golden copy cancelled, nothing was written: context canceled",
			},
			{
				name: "cancelled after the manifest is staged",
				ctx: func(t *testing.T, dst string) context.Context {
					// z.yaml, bootstrap.yaml and the manifest; the third file is in another folder.
					pattern := filepath.Join(dst, "copied", ".tk-*.tmp")
					return onceStaged{Context: t.Context(), pattern: pattern, files: 3, then: cancel}
				},
				wantErr: "golden copy cancelled, nothing was written: context canceled",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dst := t.TempDir()
				cfgPath := writeCopyFile(t, dst, "copy.yaml", config)
				writeCopyFile(t, dst, "copied/SOURCE.json", "old manifest\n")
				want := []string{"copied", "copied/SOURCE.json", "copy.yaml"}
				if tc.blocked {
					require.NoError(t, os.Mkdir(filepath.Join(dst, "copied/bootstrap.yaml"), 0o750))
					want = []string{"copied", "copied/SOURCE.json", "copied/bootstrap.yaml", "copy.yaml"}
				}

				var stdout, stderr bytes.Buffer
				code := cli.Main(tc.ctx(t, dst),
					[]string{"golden", "copy", "--config", cfgPath, "--source", src, "--root", dst},
					strings.NewReader(""), &stdout, &stderr,
					func(string) (string, bool) { return "", false }, cli.BuildInfo{Version: "test"})

				assert.Equal(t, runtime.ExitFailure, code)
				assert.Contains(t, stdout.String(), tc.wantOut)
				assert.NotContains(t, stdout.String(), "copied ")
				assert.Contains(t, stderr.String(), tc.wantErr)

				var got []string
				require.NoError(t, fs.WalkDir(os.DirFS(dst), ".", func(p string, _ fs.DirEntry, err error) error {
					if p != "." {
						got = append(got, p)
					}
					return err
				}))
				assert.ElementsMatch(t, want, got)
				manifest, err := os.ReadFile(filepath.Join(dst, "copied/SOURCE.json"))
				require.NoError(t, err)
				assert.Equal(t, "old manifest\n", string(manifest))
			})
		}
	})

	t.Run("a temporary name never takes a destination or a file that is there", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		first := golden.TempName("copied/z.yaml", 1) // the name the first temporary file would get

		cases := []struct {
			name     string
			to       string // the destination of the second file
			existing string // a file that no config names, left as it is
		}{
			{name: "the first temporary name is a destination", to: path.Base(first)},
			{name: "a destination name as long as a name can be", to: strings.Repeat("n", 250)},
			{name: "the first temporary name is on disk", to: "bootstrap.yaml", existing: first},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dst := t.TempDir()
				cfgPath := writeCopyFile(t, dst, "copy.yaml", "repository: example/source\nsourceSubdir: suites\n"+
					"targetDir: copied\nmanifest: copied/SOURCE.json\nfiles:\n  - from: z.yaml\n"+
					"  - from: bootstrap.yaml\n    to: "+tc.to+"\n")
				if tc.existing != "" {
					writeCopyFile(t, dst, tc.existing, "kept\n")
				}

				code, _, stderr := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
				require.Equal(t, runtime.ExitOK, code, stderr)

				for from, to := range map[string]string{"z.yaml": "z.yaml", "bootstrap.yaml": tc.to} {
					want, err := os.ReadFile(filepath.Join(src, "suites", from))
					require.NoError(t, err)
					got, err := os.ReadFile(filepath.Join(dst, "copied", to))
					require.NoError(t, err)
					assert.Equal(t, string(want), string(got))
				}
				if tc.existing != "" {
					got, err := os.ReadFile(filepath.Join(dst, filepath.FromSlash(tc.existing)))
					require.NoError(t, err)
					assert.Equal(t, "kept\n", string(got))
				}
			})
		}
	})

	t.Run("a failed rename stops before the manifest and leaves no empty folder", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		dst := t.TempDir()
		cfgPath := writeCopyFile(t, dst, "copy.yaml", "repository: example/source\nsourceSubdir: suites\n"+
			"targetDir: copied\nmanifest: copied/SOURCE.json\nfiles:\n  - from: z.yaml\n  - from: bootstrap.yaml\n"+
			"  - from: nested/spec.yaml\n    to: deep/new/spec.yaml\n")
		writeCopyFile(t, dst, "copied/SOURCE.json", "old manifest\n")

		// Once all is staged, make the second destination a folder that is not empty: its rename fails.
		var block sync.Once
		ctx := onceStaged{
			Context: t.Context(),
			pattern: filepath.Join(dst, "copied", ".tk-*.tmp"),
			files:   3, // z.yaml, bootstrap.yaml and the manifest; the third file is in another folder
			then: func() error {
				block.Do(func() { writeCopyFile(t, dst, "copied/bootstrap.yaml/keep", "x\n") })
				return t.Context().Err()
			},
		}
		var stdout, stderr bytes.Buffer
		code := cli.Main(ctx,
			[]string{"golden", "copy", "--config", cfgPath, "--source", src, "--root", dst},
			strings.NewReader(""), &stdout, &stderr,
			func(string) (string, bool) { return "", false }, cli.BuildInfo{Version: "test"})

		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout.String(), "FAIL bootstrap.yaml (write: rename")
		assert.NotContains(t, stdout.String(), "manifest ")
		assert.Contains(t, stderr.String(),
			"1 golden copy check(s) failed: 1 of 3 files replaced, manifest not updated\n")

		var got []string
		require.NoError(t, fs.WalkDir(os.DirFS(dst), ".", func(p string, _ fs.DirEntry, err error) error {
			if p != "." {
				got = append(got, p)
			}
			return err
		}))
		assert.ElementsMatch(t, []string{
			"copied", "copied/SOURCE.json", "copied/bootstrap.yaml", "copied/bootstrap.yaml/keep",
			"copied/z.yaml", "copy.yaml",
		}, got)
		manifest, err := os.ReadFile(filepath.Join(dst, "copied/SOURCE.json"))
		require.NoError(t, err)
		assert.Equal(t, "old manifest\n", string(manifest))
	})

	t.Run("a cancellation after the first rename does not stop the copy", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		dst := t.TempDir()
		cfgPath := writeCopyFile(t, dst, "copy.yaml", "repository: example/source\nsourceSubdir: suites\n"+
			"targetDir: copied\nmanifest: copied/SOURCE.json\nfiles:\n  - from: z.yaml\n  - from: bootstrap.yaml\n")
		// z.yaml exists only once it has been renamed into place.
		ctx := onceStaged{Context: t.Context(), pattern: filepath.Join(dst, "copied", "z.yaml"), then: cancel}
		var stdout, stderr bytes.Buffer
		code := cli.Main(ctx,
			[]string{"golden", "copy", "--config", cfgPath, "--source", src, "--root", dst},
			strings.NewReader(""), &stdout, &stderr,
			func(string) (string, bool) { return "", false }, cli.BuildInfo{Version: "test"})

		assert.Equal(t, runtime.ExitOK, code, "stderr=%s", stderr.String())
		assert.FileExists(t, filepath.Join(dst, "copied/bootstrap.yaml"))
		assert.FileExists(t, filepath.Join(dst, "copied/SOURCE.json"))
	})

	t.Run("partial source failure writes neither files nor manifest", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		dst := t.TempDir()
		cfgPath := writeCopyFile(t, dst, "copy.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: copied/SOURCE.json",
			"files:",
			"  - from: bootstrap.yaml",
			"  - from: missing.yaml",
			"  - from: z.yaml",
		}, "\n")+"\n")

		code, stdout, _ := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "FAIL missing.yaml")
		assert.NoFileExists(t, filepath.Join(dst, "copied/bootstrap.yaml"))
		assert.NoFileExists(t, filepath.Join(dst, "copied/z.yaml"))
		assert.NoFileExists(t, filepath.Join(dst, "copied/SOURCE.json"))
	})

	t.Run("refuses gitignored source file even when git status is clean", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		writeCopyFile(t, src, "suites/ignored.yaml", "secret: nope\n")
		dst := t.TempDir()
		cfgPath := writeCopyFile(t, dst, "copy.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: copied/SOURCE.json",
			"files:",
			"  - from: ignored.yaml",
		}, "\n")+"\n")

		code, stdout, _ := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "not a tracked regular file")
		assert.NoFileExists(t, filepath.Join(dst, "copied/ignored.yaml"))
		assert.NoFileExists(t, filepath.Join(dst, "copied/SOURCE.json"))
	})

	t.Run("refuses symlink escapes in source and destination", func(t *testing.T) {
		t.Parallel()
		outside := t.TempDir()
		outsideSecret := writeCopyFile(t, outside, "secret.txt", "outside-secret\n")

		src, _, _ := initCopySourceRepo(t)
		if err := os.Symlink(outsideSecret, filepath.Join(src, "suites/link.yaml")); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		runGit(t, src, "add", "suites/link.yaml")
		runGit(t, src, "commit", "-m", "add symlink")

		dst := t.TempDir()
		// 1. Tracked source symlink pointing outside source root.
		srcLinkCfg := writeCopyFile(t, dst, "src-link.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: SOURCE.json",
			"files:",
			"  - from: link.yaml",
		}, "\n")+"\n")
		code, stdout, _ := runGoldenCopy("--config", srcLinkCfg, "--source", src, "--root", dst)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "not a tracked regular file")

		// 2. Destination targetDir symlink pointing outside dst root.
		outDir := t.TempDir()
		dstDirSym := t.TempDir()
		require.NoError(t, os.Symlink(outDir, filepath.Join(dstDirSym, "copied")))
		dstCfg := writeCopyFile(t, dstDirSym, "copy.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: SOURCE.json",
			"files:",
			"  - from: bootstrap.yaml",
		}, "\n")+"\n")
		code, stdout, _ = runGoldenCopy("--config", dstCfg, "--source", src, "--root", dstDirSym)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "FAIL bootstrap.yaml")
		assert.NoFileExists(t, filepath.Join(outDir, "bootstrap.yaml"))
		assert.NoFileExists(t, filepath.Join(dstDirSym, "SOURCE.json"))

		// 3. Existing destination file symlink pointing outside dst root.
		outFile := writeCopyFile(t, t.TempDir(), "keep.yaml", "original\n")
		dstFileSym := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(dstFileSym, "copied"), 0o750))
		require.NoError(t, os.Symlink(outFile, filepath.Join(dstFileSym, "copied/bootstrap.yaml")))
		dstFileCfg := writeCopyFile(t, dstFileSym, "copy.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: SOURCE.json",
			"files:",
			"  - from: bootstrap.yaml",
		}, "\n")+"\n")
		code, stdout, _ = runGoldenCopy("--config", dstFileCfg, "--source", src, "--root", dstFileSym)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "not a regular file")
		kept, err := os.ReadFile(outFile)
		require.NoError(t, err)
		assert.Equal(t, "original\n", string(kept))

		// 4. Existing manifest symlink pointing outside dst root.
		outMF := writeCopyFile(t, t.TempDir(), "manifest.json", "orig-manifest\n")
		dstMFSym := t.TempDir()
		require.NoError(t, os.Symlink(outMF, filepath.Join(dstMFSym, "SOURCE.json")))
		dstMFCfg := writeCopyFile(t, dstMFSym, "copy.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: SOURCE.json",
			"files:",
			"  - from: bootstrap.yaml",
		}, "\n")+"\n")
		code, stdout, _ = runGoldenCopy("--config", dstMFCfg, "--source", src, "--root", dstMFSym)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "not a regular file")
		keptMF, err := os.ReadFile(outMF)
		require.NoError(t, err)
		assert.Equal(t, "orig-manifest\n", string(keptMF))
	})

	t.Run("write error skips manifest and custom git flag is respected", func(t *testing.T) {
		t.Parallel()
		src, _, _ := initCopySourceRepo(t)
		dst := t.TempDir()
		// Place a regular file where targetDir directory should be created.
		writeCopyFile(t, dst, "copied", "blocker\n")
		cfgPath := writeCopyFile(t, dst, "copy.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: SOURCE.json",
			"files:",
			"  - from: bootstrap.yaml",
		}, "\n")+"\n")
		code, stdout, _ := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "FAIL bootstrap.yaml")
		assert.NoFileExists(t, filepath.Join(dst, "SOURCE.json"))

		gitPath, err := exec.LookPath("git")
		require.NoError(t, err)
		dstOK := t.TempDir()
		code, _, stderr := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dstOK, "--git", gitPath)
		assert.Equal(t, runtime.ExitOK, code, "stderr=%s", stderr)
		assert.FileExists(t, filepath.Join(dstOK, "SOURCE.json"))

		// Manifest write failure (manifest parent is a regular file).
		dstMFBlock := t.TempDir()
		writeCopyFile(t, dstMFBlock, "mfdir", "blocker\n")
		mfBlockCfg := writeCopyFile(t, dstMFBlock, "mf-block.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: mfdir/SOURCE.json",
			"files:",
			"  - from: bootstrap.yaml",
		}, "\n")+"\n")
		code, stdout, _ = runGoldenCopy("--config", mfBlockCfg, "--source", src, "--root", dstMFBlock)
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "FAIL mfdir/SOURCE.json")

		// Check mode against empty destination, symlink destination file, symlink parent, and missing source.
		dstEmpty := t.TempDir()
		nestedCfg := writeCopyFile(t, dstEmpty, "nested.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: a/b",
			"manifest: a/SOURCE.json",
			"files:",
			"  - from: nested/spec.yaml",
			"    to: deep/spec.yaml",
		}, "\n")+"\n")
		code, stdout, _ = runGoldenCopy("--config", nestedCfg, "--source", src, "--root", dstEmpty, "--check")
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "missing destination file")

		if goruntime.GOOS != "windows" {
			dstChkSym := t.TempDir()
			extDir := t.TempDir()
			extFile := writeCopyFile(t, extDir, "f.yaml", "x\n")
			require.NoError(t, os.Symlink(extDir, filepath.Join(dstChkSym, "a")))
			code, stdout, _ = runGoldenCopy("--config", nestedCfg, "--source", src, "--root", dstChkSym, "--check")
			assert.Equal(t, runtime.ExitFailure, code)
			assert.Contains(t, stdout, "not a real directory")

			dstChkFileSym := t.TempDir()
			require.NoError(t, os.MkdirAll(filepath.Join(dstChkFileSym, "a/b/deep"), 0o750))
			require.NoError(t, os.Symlink(extFile, filepath.Join(dstChkFileSym, "a/b/deep/spec.yaml")))
			code, stdout, _ = runGoldenCopy("--config", nestedCfg, "--source", src, "--root", dstChkFileSym, "--check")
			assert.Equal(t, runtime.ExitFailure, code)
			assert.Contains(t, stdout, "not a regular file")
		}

		missSrcCfg := writeCopyFile(t, dstEmpty, "miss.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: suites",
			"targetDir: copied",
			"manifest: SOURCE.json",
			"files:",
			"  - from: does-not-exist.yaml",
		}, "\n")+"\n")
		code, stdout, _ = runGoldenCopy("--config", missSrcCfg, "--source", src, "--root", dstEmpty, "--check")
		assert.Equal(t, runtime.ExitFailure, code)
		assert.Contains(t, stdout, "not a tracked regular file")

		// Non-git source and sourceSubdir "." both handled cleanly.
		notGit := t.TempDir()
		dotCfg := writeCopyFile(t, dstEmpty, "dot.yaml", strings.Join([]string{
			"repository: example/source",
			"sourceSubdir: .",
			"targetDir: copied",
			"manifest: SOURCE.json",
			"files:",
			"  - from: suites/bootstrap.yaml",
		}, "\n")+"\n")
		code, _, _ = runGoldenCopy("--config", dotCfg, "--source", notGit, "--root", dstEmpty)
		assert.Equal(t, runtime.ExitFailure, code)
		code, _, stderr = runGoldenCopy("--config", dotCfg, "--source", src, "--root", t.TempDir())
		assert.Equal(t, runtime.ExitOK, code, "stderr=%s", stderr)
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
				name:    "absolute targetDir",
				yaml:    "repository: r\ntargetDir: /tmp/d\nmanifest: m.json\nfiles:\n  - from: a\n",
				wantErr: "targetDir",
			},
			{
				name:    "escaping targetDir",
				yaml:    "repository: r\ntargetDir: ../d\nmanifest: m.json\nfiles:\n  - from: a\n",
				wantErr: "targetDir",
			},
			{
				name:    "absolute manifest",
				yaml:    "repository: r\ntargetDir: d\nmanifest: /tmp/m.json\nfiles:\n  - from: a\n",
				wantErr: "manifest",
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
				name:    "empty decoded base64",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nreplacements:\n  - findBase64: \"\\n\"\n    replace: X\nfiles:\n  - from: a\n",
				wantErr: "decodes to empty string",
			},
			{
				name:    "duplicate destination",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n    to: same\n  - from: b\n    to: same\n",
				wantErr: "duplicate destination path",
			},
			{
				name:    "normalized duplicate destination",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n    to: same\n  - from: b\n    to: ./same\n",
				wantErr: "duplicate destination path",
			},
			{
				name:    "manifest collides with destination",
				yaml:    "repository: r\ntargetDir: copied\nmanifest: copied/SOURCE.json\nfiles:\n  - from: a\n    to: SOURCE.json\n",
				wantErr: "duplicate destination path",
			},
			{
				name:    "destination inside another destination",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n  - from: b\n    to: a/b\n",
				wantErr: `destination path "d/a/b" is inside destination path "d/a"`,
			},
			{
				name: "the first nested destination in config order is named",
				yaml: "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n" +
					"  - from: z/1\n  - from: a\n  - from: z\n  - from: b\n    to: a/2\n",
				wantErr: `destination path "d/z/1" is inside destination path "d/z"`,
			},
			{
				name:    "manifest inside a destination",
				yaml:    "repository: r\ntargetDir: d\nmanifest: d/a/m.json\nfiles:\n  - from: a\n",
				wantErr: `destination path "d/a/m.json" is inside destination path "d/a"`,
			},
			{
				name:    "destinations that differ only by case",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n  - from: A\n",
				wantErr: `destination paths "d/a" and "d/A" differ only by case`,
			},
			{
				name:    "manifest and destination that differ only by case",
				yaml:    "repository: r\ntargetDir: d\nmanifest: d/source.json\nfiles:\n  - from: SOURCE.json\n",
				wantErr: `destination paths "d/source.json" and "d/SOURCE.json" differ only by case`,
			},
			{
				name:    "nested destinations that differ by case",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n  - from: b\n    to: A/b\n",
				wantErr: `destination path "d/A/b" is inside destination path "d/a"`,
			},
			{
				name: "non-ASCII letters that differ only by case",
				yaml: "repository: r\nsourceSubdir: suites\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: z.yaml\n    to: ä\n" +
					"  - from: bootstrap.yaml\n    to: Ä\n",
				wantErr: `destination paths "d/ä" and "d/Ä" differ only by case`,
			},
			{
				name: "a dotless i is another letter than i",
				yaml: "repository: r\nsourceSubdir: suites\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: z.yaml\n    to: ı\n" +
					"  - from: bootstrap.yaml\n    to: i\n",
			},
			{
				name: "two ASCII destinations",
				yaml: "repository: r\nsourceSubdir: suites\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: z.yaml\n    to: one\n" +
					"  - from: bootstrap.yaml\n    to: two\n",
			},
			{
				name:    "a file in .git",
				yaml:    "repository: r\ntargetDir: .git\nmanifest: m.json\nfiles:\n  - from: a\n    to: HEAD\n",
				wantErr: `destination path ".git/HEAD" has a .git component`,
			},
			{
				name:    "a file in a nested .git",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n    to: sub/.git/config\n",
				wantErr: `destination path "d/sub/.git/config" has a .git component`,
			},
			{
				name:    "a manifest in .git of another case",
				yaml:    "repository: r\ntargetDir: d\nmanifest: .GIT/x\nfiles:\n  - from: a\n",
				wantErr: `destination path ".GIT/x" has a .git component`,
			},
			{
				name: "names that only look like .git",
				yaml: "repository: r\nsourceSubdir: suites\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: z.yaml\n" +
					"    to: .github/x\n  - from: bootstrap.yaml\n    to: a.git/x\n",
			},
			{
				name:    "escaping file from",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: ../a\n",
				wantErr: "from",
			},
			{
				name:    "absolute file from",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: /etc/passwd\n",
				wantErr: "from",
			},
			{
				name:    "escaping file to",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n    to: ../escape\n",
				wantErr: "to",
			},
			{
				name:    "absolute file to",
				yaml:    "repository: r\ntargetDir: d\nmanifest: m.json\nfiles:\n  - from: a\n    to: /tmp/escape\n",
				wantErr: "to",
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				dst := t.TempDir()
				cfgPath := writeCopyFile(t, dst, "bad.yaml", tc.yaml)
				code, _, stderr := runGoldenCopy("--config", cfgPath, "--source", src, "--root", dst)
				if tc.wantErr == "" {
					assert.Equal(t, runtime.ExitOK, code, "stderr=%s", stderr)
					return
				}
				assert.Equal(t, runtime.ExitUsage, code)
				assert.Contains(t, stderr, tc.wantErr)
			})
		}
	})
}
