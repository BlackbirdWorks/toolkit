package lint_test

import (
	"context"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/lint"
)

type cancelOnMatchWriter struct {
	w      io.Writer
	substr string
	cancel context.CancelFunc
}

func (c *cancelOnMatchWriter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	if strings.Contains(string(p), c.substr) {
		c.cancel()
	}
	return n, err
}

func TestChangedCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		setup         func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd)
		cancelOn      string
		wantErr       bool
		wantStdout    string
		wantStdoutAll []string
		wantStderrAll []string
	}{
		{
			name: "lists changed and modimpact packages skipping excluded dirs",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n\nrequire example.com/dep v1.0.0\n")
				writeFile(t, dir, "pkg/uses/uses.go", "package uses\n\nimport _ \"example.com/dep\"\n")
				writeFile(t, dir, "pkg/other/other.go", "package other\n\nfunc O() {}\n")
				writeFile(t, dir, "pkg/testdata/td.go", "package td\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				runGit(t, dir, "checkout", "-q", "-b", "feat")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n\nrequire example.com/dep v1.1.0\n")
				writeFile(t, dir, "pkg/other/other.go", "package other\n\nfunc O() int { return 1 }\n")
				writeFile(t, dir, "pkg/testdata/td.go", "package td\nfunc T() {}\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "bump")
				return nil, nil, lint.ChangedCmd{
					Base:        "main",
					List:        true,
					ExcludeDirs: []string{"testdata", "vendor"},
					Dir:         dir,
				}
			},
			wantStdout: "./pkg/other\n./pkg/uses\n",
		},
		{
			name: "intersects resolved packages with --only file",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n")
				writeFile(t, dir, "pkg/a/a.go", "package a\n")
				writeFile(t, dir, "pkg/b/b.go", "package b\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				onlyFile := writeFile(t, dir, "only.txt", "./pkg/a\n")
				return nil, nil, lint.ChangedCmd{
					Files: []string{"pkg/a/a.go", "pkg/b/b.go"},
					Only:  onlyFile,
					List:  true,
					Dir:   dir,
				}
			},
			wantStdout: "./pkg/a\n",
		},
		{
			name: "empty --only intersection logs no matching packages to stderr in list mode",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n")
				writeFile(t, dir, "root.go", "package app\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				onlyEmpty := writeFile(t, dir, "only.txt", "./other\n")
				return nil, nil, lint.ChangedCmd{
					Files: []string{"root.go"},
					Only:  onlyEmpty,
					List:  true,
					Dir:   dir,
				}
			},
			wantStderrAll: []string{"no matching packages"},
		},
		{
			name: "root package resolves to dot",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n")
				writeFile(t, dir, "root.go", "package app\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				return nil, nil, lint.ChangedCmd{
					Files: []string{"root.go"},
					List:  true,
					Dir:   dir,
				}
			},
			wantStdout: ".\n",
		},
		{
			name: "wip mode includes untracked files and HEAD~1",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "one")
				writeFile(t, dir, "pkg/prev/p.go", "package prev\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "two")
				writeFile(t, dir, "pkg/wip/wip.go", "package wip\n")
				return nil, nil, lint.ChangedCmd{WIP: true, List: true, ExcludeDirs: []string{"testdata"}, Dir: dir}
			},
			wantStdoutAll: []string{"./pkg/prev", "./pkg/wip"},
		},
		{
			name: "no changed files exits cleanly",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/app\n\ngo 1.24\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				return nil, nil, lint.ChangedCmd{Base: "main", Dir: dir}
			},
			wantStdoutAll: []string{"no changed Go files"},
		},
		{
			name: "executes injected golangci-lint cleanly in multiple batches with default concurrency",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, "pkg/a/a.go", "package a\n\nfunc A() int { return 1 }\n")
				writeFile(t, dir, "pkg/b/b.go", "package b\n\nfunc B() int { return 2 }\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				fakeGL := writeFakeScript(t, dir, "golangci-lint", "exit 0\n")
				return nil, map[string]string{"GOFLAGS": "-p=bad"}, lint.ChangedCmd{
					Files:        []string{"pkg/a/a.go", "pkg/b/b.go"},
					BatchSize:    1,
					Timeout:      "1m",
					Concurrency:  0,
					LockRetries:  1,
					Dir:          dir,
					GolangciLint: fakeGL,
				}
			},
			wantStdoutAll: []string{"SUMMARY: OK"},
		},
		{
			name: "empty base and single-commit wip handle missing merge base cleanly",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "only")
				return nil, nil, lint.ChangedCmd{Base: "", WIP: true, Dir: dir}
			},
			wantStdoutAll: []string{"no changed Go files"},
		},
		{
			name: "full trigger notice GOFLAGS concurrency and lock retry succeed",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, "pkg/a/a.go", "package a\n\nfunc A() {}\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				runGit(t, dir, "checkout", "-q", "-b", "feat")
				writeFile(t, dir, ".golangci.yml", "version: \"2\"\n")
				writeFile(t, dir, "pkg/a/a.go", "package a\n\nfunc A() int { return 1 }\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "feat")
				countFile := filepath.Join(dir, "attempts")
				fakeGL := writeFakeScript(t, dir, "golangci-lint",
					"if [ ! -f "+countFile+" ]; then\n  echo 1 > "+countFile+"\n  echo 'parallel golangci-lint is running'\n  exit 1\nfi\nexit 0\n",
				)
				return nil, map[string]string{"GOFLAGS": "-p=2"}, lint.ChangedCmd{
					Base:         "main",
					FullTrigger:  []string{".golangci.yml"},
					BatchSize:    10,
					Timeout:      "1m",
					LockRetries:  2,
					LockWait:     time.Millisecond,
					ExcludeDirs:  []string{"testdata"},
					Dir:          dir,
					GolangciLint: fakeGL,
				}
			},
			wantStdoutAll: []string{"trigger file changed", "holds the lock; retry 1/2", "SUMMARY: OK"},
		},
		{
			name: "lock retry stops cleanly when context canceled",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, "pkg/a/a.go", "package a\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				fakeGL := writeFakeScript(t, dir, "golangci-lint", "echo 'parallel golangci-lint is running'\nexit 1\n")
				return nil, nil, lint.ChangedCmd{
					Files:        []string{"pkg/a/a.go"},
					Timeout:      "1m",
					Concurrency:  1,
					LockRetries:  5,
					LockWait:     time.Hour,
					Dir:          dir,
					GolangciLint: fakeGL,
				}
			},
			cancelOn:      "holds the lock; retry",
			wantErr:       true,
			wantStdoutAll: []string{"holds the lock; retry 1/5"},
		},
		{
			name: "parses reported issue count from failing linter",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, "pkg/a/a.go", "package a\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				fakeGL := writeFakeScript(t, dir, "golangci-lint", "echo '2 issues.'\nexit 1\n")
				return nil, nil, lint.ChangedCmd{
					Files:        []string{"pkg/a/a.go"},
					BatchSize:    10,
					Timeout:      "1m",
					Concurrency:  1,
					Dir:          dir,
					GolangciLint: fakeGL,
				}
			},
			wantErr:       true,
			wantStdoutAll: []string{"2 issue(s)"},
		},
		{
			name: "flags tool failure when linter exits non-zero with zero issues",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, "pkg/a/a.go", "package a\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				fakeGL := writeFakeScript(t, dir, "golangci-lint", "exit 2\n")
				return nil, nil, lint.ChangedCmd{
					Files:        []string{"pkg/a/a.go"},
					Timeout:      "1m",
					Concurrency:  1,
					Dir:          dir,
					GolangciLint: fakeGL,
				}
			},
			wantErr:       true,
			wantStdoutAll: []string{"tool failure"},
		},
		{
			name: "logs timeout notice when context deadline exceeded appears in output",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, "pkg/a/a.go", "package a\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				fakeGL := writeFakeScript(t, dir, "golangci-lint", "echo 'context deadline exceeded'\nexit 1\n")
				return nil, nil, lint.ChangedCmd{
					Files:        []string{"pkg/a/a.go"},
					Timeout:      "1m",
					Concurrency:  1,
					Dir:          dir,
					GolangciLint: fakeGL,
				}
			},
			wantErr:       true,
			wantStdoutAll: []string{"TIMEOUT"},
		},
		{
			name: "non-git dir returns error",
			setup: func(_ *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				return nil, nil, lint.ChangedCmd{Base: "main", Dir: dir}
			},
			wantErr: true,
		},
		{
			name: "invalid timeout returns error",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, "root.go", "package demo\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				return nil, nil, lint.ChangedCmd{Files: []string{"root.go"}, Timeout: "not-a-dur", Dir: dir}
			},
			wantErr: true,
		},
		{
			name: "missing only file returns error",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, "root.go", "package demo\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				return nil, nil, lint.ChangedCmd{Files: []string{"root.go"}, Only: filepath.Join(dir, "nope"), Dir: dir}
			},
			wantErr: true,
		},
		{
			name: "excludes dot-dirs and path-prefix entries while keeping matching sub-name",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, ".hidden/h.go", "package h\n")
				writeFile(t, dir, "pkg/.dot/d.go", "package d\n")
				writeFile(t, dir, "desktop/main.go", "package main\n")
				writeFile(t, dir, "pkg/desktop/ok.go", "package desktop\n")
				writeFile(t, dir, "sub/mod/a.go", "package mod\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				return nil, nil, lint.ChangedCmd{
					Files:       []string{".hidden/h.go", "pkg/.dot/d.go", "desktop/main.go", "pkg/desktop/ok.go", "sub/mod/a.go"},
					ExcludeDirs: []string{"/desktop", "sub/mod"},
					List:        true,
					Dir:         dir,
				}
			},
			wantStdout: "./pkg/desktop\n",
		},
		{
			name: "detects build tags groups invocations and skips ignore-only package",
			setup: func(t *testing.T, dir string) (context.Context, map[string]string, lint.ChangedCmd) {
				t.Helper()
				runGit(t, dir, "init", "-q", "-b", "main")
				writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
				writeFile(t, dir, "pkg/plain/p.go", "package plain\n\nfunc P() {}\n")
				writeFile(t, dir, "pkg/e2e/e_test.go", "//go:build e2e && !windows\n\npackage e2e\n\nimport \"testing\"\n\nfunc TestE(t *testing.T) {}\n")
				writeFile(t, dir, "pkg/ign/i.go", "//go:build ignore\n\npackage ign\n")
				runGit(t, dir, "add", ".")
				runGit(t, dir, "commit", "-q", "-m", "base")
				cacheDir := filepath.Join(dir, "gocache")
				fakeGL := writeFakeScript(t, dir, "golangci-lint", "echo \"GL_ARGS: $*\"\nexit 0\n")
				return nil, nil, lint.ChangedCmd{
					Files:        []string{"pkg/plain/p.go", "pkg/e2e/e_test.go", "pkg/ign/i.go"},
					Timeout:      "1m",
					Concurrency:  1,
					Dir:          dir,
					GolangciLint: fakeGL,
					TrimCache:    "both",
					TrimCacheDir: cacheDir,
				}
			},
			wantStdoutAll: []string{
				"pkg/e2e is build-tagged -- using tags: e2e",
				"skipping ./pkg/ign",
				"--build-tags e2e",
				"cache-trim:",
				"SUMMARY: OK",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, env, cmd := tc.setup(t, t.TempDir())
			var cancel context.CancelFunc
			if tc.cancelOn != "" {
				if ctx == nil {
					ctx = context.Background()
				}
				ctx, cancel = context.WithCancel(ctx)
				t.Cleanup(cancel)
			}
			rt, stdout, stderr := makeRT(ctx, env)
			if tc.cancelOn != "" {
				rt.Stdout = &cancelOnMatchWriter{w: stdout, substr: tc.cancelOn, cancel: cancel}
			}
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			if tc.wantStdout != "" {
				assert.Equal(t, tc.wantStdout, stdout.String())
			}
			for _, want := range tc.wantStdoutAll {
				assert.Contains(t, stdout.String(), want)
			}
			for _, want := range tc.wantStderrAll {
				assert.Contains(t, stderr.String(), want)
			}
		})
	}
}
