package docker_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/docker"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func newRuntime(ctx context.Context) (*runtime.Runtime, *bytes.Buffer, *bytes.Buffer) {
	if ctx == nil {
		ctx = context.Background()
	}
	var stdout, stderr bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    ctx,
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &stderr,
	}
	return rt, &stdout, &stderr
}

func writeFakeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	bin := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(bin, []byte("#!/usr/bin/env bash\n"+body), 0o755))
	return bin
}

func writeFakeDocker(t *testing.T, dir, amdDigest, armDigest string) string {
	t.Helper()
	script := `set -euo pipefail
case "$1" in
  pull) exit 0 ;;
  buildx)
    cat <<JSON
{"manifests":[
  {"digest":"` + amdDigest + `","platform":{"os":"linux","architecture":"amd64"}},
  {"digest":"` + armDigest + `","platform":{"os":"linux","architecture":"arm64"}},
  {"digest":"sha256:` + strings.Repeat("f", 64) + `","platform":{"os":"unknown","architecture":"unknown"}}
]}
JSON
    ;;
  run)
    echo "semaffore 1.2.3"
    ;;
  *)
    exit 1
    ;;
esac
`
	return writeFakeScript(t, dir, "fake-docker", script)
}

func makeArchive(t *testing.T, path string, dirs []string, files map[string]string) {
	t.Helper()
	f, err := os.Create(path)
	require.NoError(t, err)
	defer f.Close()
	gw := gzip.NewWriter(f)
	tw := tar.NewWriter(gw)
	for _, d := range dirs {
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name:     d,
			Mode:     0o755,
			Typeflag: tar.TypeDir,
		}))
	}
	for name, content := range files {
		body := []byte(content)
		require.NoError(t, tw.WriteHeader(&tar.Header{
			Name:     name,
			Mode:     0o755,
			Size:     int64(len(body)),
			Typeflag: tar.TypeReg,
		}))
		_, err = tw.Write(body)
		require.NoError(t, err)
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gw.Close())
}

func TestPullCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		setup        func(t *testing.T, dir string) (context.Context, docker.PullCmd)
		wantErr      bool
		wantExitCode int
		wantStdout   string
		wantStderr   string
	}{
		{
			name: "pulls image extracted from file",
			setup: func(t *testing.T, dir string) (context.Context, docker.PullCmd) {
				t.Helper()
				srcFile := filepath.Join(dir, "const.go")
				require.NoError(t, os.WriteFile(srcFile, []byte(`const Image = "ghcr.io/o/app:v1"`+"\n"), 0o600))
				fake := writeFakeScript(t, dir, "docker", "exit 0\n")
				return nil, docker.PullCmd{
					ExtractFrom: srcFile + `:Image = "([^"]+)"`,
					Attempts:    1,
					Concurrency: 0,
					Docker:      fake,
				}
			},
		},
		{
			name: "empty images returns ExitUsage",
			setup: func(_ *testing.T, dir string) (context.Context, docker.PullCmd) {
				return nil, docker.PullCmd{Docker: filepath.Join(dir, "docker")}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitUsage,
		},
		{
			name: "extract-from without colon fails",
			setup: func(_ *testing.T, _ string) (context.Context, docker.PullCmd) {
				return nil, docker.PullCmd{ExtractFrom: "invalid"}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
			wantStderr:   "::error::",
		},
		{
			name: "extract-from missing file fails",
			setup: func(_ *testing.T, dir string) (context.Context, docker.PullCmd) {
				return nil, docker.PullCmd{ExtractFrom: filepath.Join(dir, "missing") + `:(.*)`}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
			wantStderr:   "::error::",
		},
		{
			name: "extract-from invalid regex fails",
			setup: func(t *testing.T, dir string) (context.Context, docker.PullCmd) {
				t.Helper()
				src := filepath.Join(dir, "f.txt")
				require.NoError(t, os.WriteFile(src, []byte("x"), 0o600))
				return nil, docker.PullCmd{ExtractFrom: src + `:[bad`}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
		},
		{
			name: "extract-from without match fails",
			setup: func(t *testing.T, dir string) (context.Context, docker.PullCmd) {
				t.Helper()
				src := filepath.Join(dir, "f.txt")
				require.NoError(t, os.WriteFile(src, []byte("nothing"), 0o600))
				return nil, docker.PullCmd{ExtractFrom: src + `:Image = "([^"]+)"`}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
		},
		{
			name: "retries then succeeds",
			setup: func(t *testing.T, dir string) (context.Context, docker.PullCmd) {
				t.Helper()
				marker := filepath.Join(dir, "pulled")
				fake := writeFakeScript(t, dir, "docker", "if [ ! -f "+marker+" ]; then echo 1 > "+marker+"; exit 1; fi\nexit 0\n")
				return nil, docker.PullCmd{
					Images:   []string{"alpine:latest"},
					Attempts: 2,
					Pause:    time.Millisecond,
					Docker:   fake,
				}
			},
		},
		{
			name: "context canceled during retry pause returns warning or error",
			setup: func(t *testing.T, dir string) (context.Context, docker.PullCmd) {
				t.Helper()
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				fake := writeFakeScript(t, dir, "docker", "exit 1\n")
				return ctx, docker.PullCmd{
					Images:      []string{"alpine:latest"},
					Attempts:    3,
					Pause:       time.Hour,
					FailOnError: true,
					Docker:      fake,
				}
			},
		},
		{
			name: "pull failure warns when FailOnError is false",
			setup: func(t *testing.T, dir string) (context.Context, docker.PullCmd) {
				t.Helper()
				fake := writeFakeScript(t, dir, "docker", "exit 1\n")
				return nil, docker.PullCmd{Images: []string{"bad:tag"}, Attempts: 1, Docker: fake}
			},
			wantStdout: "::warning::",
		},
		{
			name: "pull failure errors when FailOnError is true",
			setup: func(t *testing.T, dir string) (context.Context, docker.PullCmd) {
				t.Helper()
				fake := writeFakeScript(t, dir, "docker", "exit 1\n")
				return nil, docker.PullCmd{Images: []string{"bad:tag"}, Attempts: 1, FailOnError: true, Docker: fake}
			},
			wantErr:      true,
			wantExitCode: runtime.ExitFailure,
			wantStderr:   "::error::",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cmd := tc.setup(t, t.TempDir())
			rt, stdout, stderr := newRuntime(ctx)
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				assert.Equal(t, tc.wantExitCode, runtime.ExitCodeOf(err))
			} else {
				require.NoError(t, err)
			}
			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" {
				assert.Contains(t, stderr.String(), tc.wantStderr)
			}
		})
	}
}

func TestPlatformDigestCmd(t *testing.T) {
	t.Parallel()

	amd := "sha256:" + strings.Repeat("a", 64)
	arm := "sha256:" + strings.Repeat("b", 64)
	idx := "ghcr.io/o/app@sha256:" + strings.Repeat("c", 64)

	tests := []struct {
		name         string
		ref          string
		platform     string
		dockerScript string
		wantErr      bool
		wantStdout   string
		wantStderr   string
	}{
		{
			name:       "resolves linux/amd64 digest",
			ref:        idx,
			platform:   "linux/amd64",
			wantStdout: "ghcr.io/o/app@" + amd + "\n",
		},
		{
			name:         "invalid json fails with error annotation",
			ref:          idx,
			platform:     "linux/amd64",
			dockerScript: "echo not-json\n",
			wantErr:      true,
			wantStderr:   "::error::",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			var fake string
			if tc.dockerScript != "" {
				fake = writeFakeScript(t, dir, "docker", tc.dockerScript)
			} else {
				fake = writeFakeDocker(t, dir, amd, arm)
			}

			rt, stdout, stderr := newRuntime(nil)
			err := (&docker.PlatformDigestCmd{Ref: tc.ref, Platform: tc.platform, Docker: fake}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, stderr.String(), tc.wantStderr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantStdout, stdout.String())
		})
	}
}

func TestResolvePlatformDigest(t *testing.T) {
	t.Parallel()

	amd := "sha256:" + strings.Repeat("a", 64)
	arm := "sha256:" + strings.Repeat("b", 64)
	idx := "ghcr.io/o/app@sha256:" + strings.Repeat("c", 64)

	tests := []struct {
		name         string
		ref          string
		platform     string
		dockerScript string
		want         string
		wantErr      bool
	}{
		{name: "valid amd64", ref: idx, platform: "linux/amd64", want: "ghcr.io/o/app@" + amd},
		{name: "non-digest ref", ref: "ghcr.io/o/app:latest", platform: "linux/amd64", wantErr: true},
		{name: "invalid platform missing slash", ref: idx, platform: "invalid", wantErr: true},
		{name: "invalid platform empty os", ref: idx, platform: "/amd64", wantErr: true},
		{name: "invalid platform empty arch", ref: idx, platform: "linux/", wantErr: true},
		{name: "inspect failure", ref: idx, platform: "linux/amd64", dockerScript: "exit 1\n", wantErr: true},
		{name: "invalid json", ref: idx, platform: "linux/amd64", dockerScript: "echo bad\n", wantErr: true},
		{name: "no matching platform", ref: idx, platform: "windows/amd64", wantErr: true},
		{
			name:         "duplicate matching platform",
			ref:          idx,
			platform:     "linux/amd64",
			dockerScript: `echo '{"manifests":[{"digest":"` + amd + `","platform":{"os":"linux","architecture":"amd64"}},{"digest":"` + arm + `","platform":{"os":"linux","architecture":"amd64"}}]}'` + "\n",
			wantErr:      true,
		},
		{
			name:         "invalid digest format",
			ref:          idx,
			platform:     "linux/amd64",
			dockerScript: `echo '{"manifests":[{"digest":"sha256:short","platform":{"os":"linux","architecture":"amd64"}}]}'` + "\n",
			wantErr:      true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			var fake string
			if tc.dockerScript != "" {
				fake = writeFakeScript(t, dir, "docker", tc.dockerScript)
			} else {
				fake = writeFakeDocker(t, dir, amd, arm)
			}

			rt, _, _ := newRuntime(nil)
			got, err := docker.ResolvePlatformDigest(rt, fake, tc.ref, tc.platform)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestVerifyImageCmd(t *testing.T) {
	t.Parallel()

	amd := "sha256:" + strings.Repeat("a", 64)
	arm := "sha256:" + strings.Repeat("b", 64)
	idx := "ghcr.io/o/app@sha256:" + strings.Repeat("c", 64)

	tests := []struct {
		name          string
		dockerScript  string
		version       string
		prefix        string
		platforms     []string
		wantErr       bool
		wantStdoutAll []string
		wantStderr    string
	}{
		{
			name:          "verifies multi-arch image skipping unknown platform",
			version:       "1.2.3",
			prefix:        "semaffore",
			platforms:     []string{"linux/amd64", "linux/arm64"},
			wantStdoutAll: []string{"linux/amd64", "linux/arm64"},
		},
		{
			name:          "verifies bare version with empty prefix",
			dockerScript:  "case \"$1\" in\n  buildx) echo '{\"manifests\":[{\"digest\":\"" + amd + "\",\"platform\":{\"os\":\"linux\",\"architecture\":\"amd64\"}}]}' ;;\n  run) echo '1.2.3' ;;\n  *) exit 1 ;;\nesac\n",
			version:       "1.2.3",
			prefix:        "",
			platforms:     []string{"linux/amd64"},
			wantStdoutAll: []string{"1.2.3"},
		},
		{
			name:         "inspect failure",
			dockerScript: "exit 1\n",
			version:      "1.2.3",
			prefix:       "semaffore",
			platforms:    []string{"linux/amd64"},
			wantErr:      true,
			wantStderr:   "::error::",
		},
		{
			name:         "bad json from inspect",
			dockerScript: "echo not-json\n",
			version:      "1.0.0",
			platforms:    []string{"linux/amd64"},
			wantErr:      true,
			wantStderr:   "::error::",
		},
		{
			name:       "platform mismatch",
			version:    "1.2.3",
			prefix:     "semaffore",
			platforms:  []string{"linux/amd64"},
			wantErr:    true,
			wantStderr: "::error::",
		},
		{
			name:         "platform with variant mismatch reports variant",
			dockerScript: `echo '{"manifests":[{"digest":"` + amd + `","platform":{"os":"linux","architecture":"arm","variant":"v7"}}]}'` + "\n",
			version:      "1.2.3",
			prefix:       "semaffore",
			platforms:    []string{"linux/arm64"},
			wantErr:      true,
			wantStderr:   "linux/arm/v7",
		},
		{
			name:         "docker run error",
			dockerScript: "case \"$1\" in\n  buildx) echo '{\"manifests\":[{\"digest\":\"" + amd + "\",\"platform\":{\"os\":\"linux\",\"architecture\":\"amd64\"}}]}' ;;\n  run) exit 1 ;;\nesac\n",
			version:      "1.2.3",
			prefix:       "semaffore",
			platforms:    []string{"linux/amd64"},
			wantErr:      true,
			wantStderr:   "does not run",
		},
		{
			name:       "version mismatch",
			version:    "9.9.9",
			prefix:     "semaffore",
			platforms:  []string{"linux/amd64", "linux/arm64"},
			wantErr:    true,
			wantStderr: "reports",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			var fake string
			if tc.dockerScript != "" {
				fake = writeFakeScript(t, dir, "docker", tc.dockerScript)
			} else {
				fake = writeFakeDocker(t, dir, amd, arm)
			}

			rt, stdout, stderr := newRuntime(nil)
			err := (&docker.VerifyImageCmd{
				Ref:       idx,
				Version:   tc.version,
				Prefix:    tc.prefix,
				Platforms: tc.platforms,
				Docker:    fake,
			}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, stderr.String(), tc.wantStderr)
				return
			}
			require.NoError(t, err)
			for _, want := range tc.wantStdoutAll {
				assert.Contains(t, stdout.String(), want)
			}
		})
	}
}

func TestVerifyArchivesCmd(t *testing.T) {
	t.Parallel()

	amd := "sha256:" + strings.Repeat("a", 64)
	arm := "sha256:" + strings.Repeat("b", 64)
	idx := "ghcr.io/o/app@sha256:" + strings.Repeat("c", 64)

	tests := []struct {
		name          string
		setup         func(t *testing.T, dir string)
		dockerScript  string
		ref           string
		version       string
		wantErr       bool
		wantStdoutAll []string
		wantStderr    string
	}{
		{
			name: "verifies x86_64 and arm64 archives",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				makeArchive(t, filepath.Join(dir, "semaffore_1.2.3_Linux_x86_64.tar.gz"), nil, map[string]string{"semaffore": "bin"})
				makeArchive(t, filepath.Join(dir, "semaffore_1.2.3_Linux_arm64.tar.gz"), nil, map[string]string{"semaffore": "bin"})
			},
			ref:           idx,
			version:       "1.2.3",
			wantStdoutAll: []string{"Linux_x86_64.tar.gz", "Linux_arm64.tar.gz"},
		},
		{
			name: "rejects unexpected archive name",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				makeArchive(t, filepath.Join(dir, "extra.tar.gz"), nil, map[string]string{"semaffore": "bin"})
			},
			ref:        idx,
			version:    "1.2.3",
			wantErr:    true,
			wantStderr: "unexpected archive",
		},
		{
			name: "rejects missing arm64 archive",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				makeArchive(t, filepath.Join(dir, "semaffore_1.2.3_Linux_x86_64.tar.gz"), nil, map[string]string{"semaffore": "bin"})
			},
			ref:        idx,
			version:    "1.2.3",
			wantErr:    true,
			wantStderr: "want archives",
		},
		{
			name: "rejects duplicate platform archive",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				makeArchive(t, filepath.Join(dir, "a_Linux_x86_64.tar.gz"), nil, map[string]string{"semaffore": "bin"})
				makeArchive(t, filepath.Join(dir, "b_Linux_x86_64.tar.gz"), nil, map[string]string{"semaffore": "bin"})
			},
			ref:        idx,
			version:    "1.2.3",
			wantErr:    true,
			wantStderr: "two archives",
		},
		{
			name: "rejects archive with missing binary",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				makeArchive(t, filepath.Join(dir, "a_Linux_x86_64.tar.gz"), nil, map[string]string{"other": "bin"})
				makeArchive(t, filepath.Join(dir, "a_Linux_arm64.tar.gz"), nil, map[string]string{"other": "bin"})
			},
			ref:        idx,
			version:    "1.2.3",
			wantErr:    true,
			wantStderr: "holds 0 files",
		},
		{
			name: "rejects path traversal entry",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				makeArchive(t, filepath.Join(dir, "a_Linux_x86_64.tar.gz"), nil, map[string]string{"../escape": "bin"})
			},
			ref:        idx,
			version:    "1.2.3",
			wantErr:    true,
			wantStderr: "escapes destination",
		},
		{
			name: "rejects corrupt gzip archive",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(dir, "a_Linux_x86_64.tar.gz"), []byte("not-gzip"), 0o600))
			},
			ref:        idx,
			version:    "1.2.3",
			wantErr:    true,
			wantStderr: "extract",
		},
		{
			name: "rejects non-digest ref during archive verification",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				makeArchive(t, filepath.Join(dir, "a_Linux_x86_64.tar.gz"), nil, map[string]string{"semaffore": "bin"})
			},
			ref:        "ghcr.io/o/app:latest",
			version:    "1.2.3",
			wantErr:    true,
			wantStderr: "not a reference by digest",
		},
		{
			name: "rejects failing docker run on archive binary",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				makeArchive(t, filepath.Join(dir, "a_Linux_x86_64.tar.gz"), nil, map[string]string{"semaffore": "bin"})
			},
			dockerScript: "case \"$1\" in\n  buildx) echo '{\"manifests\":[{\"digest\":\"" + amd + "\",\"platform\":{\"os\":\"linux\",\"architecture\":\"amd64\"}}]}' ;;\n  run) exit 1 ;;\nesac\n",
			ref:          idx,
			version:      "1.2.3",
			wantErr:      true,
			wantStderr:   "does not run",
		},
		{
			name: "rejects wrong version reported by nested binary",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				makeArchive(t, filepath.Join(dir, "a_Linux_x86_64.tar.gz"), []string{"sub/"}, map[string]string{"sub/semaffore": "bin"})
				makeArchive(t, filepath.Join(dir, "a_Linux_arm64.tar.gz"), []string{"sub/"}, map[string]string{"sub/semaffore": "bin"})
			},
			ref:        idx,
			version:    "9.9.9",
			wantErr:    true,
			wantStderr: "reports",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			archDir := filepath.Join(dir, "archives")
			require.NoError(t, os.MkdirAll(archDir, 0o755))
			tc.setup(t, archDir)

			var fake string
			if tc.dockerScript != "" {
				fake = writeFakeScript(t, dir, "docker", tc.dockerScript)
			} else {
				fake = writeFakeDocker(t, dir, amd, arm)
			}

			rt, stdout, stderr := newRuntime(nil)
			err := (&docker.VerifyArchivesCmd{
				Dir:     archDir,
				Ref:     tc.ref,
				Version: tc.version,
				Binary:  "semaffore",
				Prefix:  "semaffore",
				Docker:  fake,
			}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, stderr.String(), tc.wantStderr)
				return
			}
			require.NoError(t, err)
			for _, want := range tc.wantStdoutAll {
				assert.Contains(t, stdout.String(), want)
			}
		})
	}
}
