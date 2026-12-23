package check_test

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/check"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func writeFile(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func makeRT(outPath string) (*runtime.Runtime, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &stderr,
		LookupEnv: func(k string) (string, bool) {
			if k == "GITHUB_OUTPUT" {
				return outPath, outPath != ""
			}
			return "", false
		},
	}
	return rt, &stdout, &stderr
}

func initGitRepo(t *testing.T, dir string, commits []map[string]string) {
	t.Helper()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + dir,
			"GIT_CONFIG_GLOBAL=" + os.DevNull,
			"GIT_CONFIG_SYSTEM=" + os.DevNull,
			"GIT_CONFIG_COUNT=4",
			"GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=test",
			"GIT_CONFIG_KEY_1=user.email", "GIT_CONFIG_VALUE_1=test@example.invalid",
			"GIT_CONFIG_KEY_2=commit.gpgsign", "GIT_CONFIG_VALUE_2=false",
			"GIT_CONFIG_KEY_3=tag.gpgsign", "GIT_CONFIG_VALUE_3=false",
		}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "git %v: %s", args, string(out))
	}
	runGit("init", "-q", "-b", "main")
	for i, files := range commits {
		for rel, content := range files {
			writeFile(t, dir, rel, content)
		}
		runGit("add", ".")
		runGit("commit", "-q", "-m", "commit-"+string(rune('0'+i)))
	}
}

func TestGoSumCmd(t *testing.T) {
	t.Parallel()

	validLine := "golang.org/x/text v0.3.0 h1:g61tztE5qeGQ89tm6NTjjM9VPIm088od1l6aSorWRWg=\n"
	validMod := "golang.org/x/text v0.3.0/go.mod h1:NqM8EUOU14njkJ3fqMW+pc6Ldnwhi/IjpwHt7yyuwOQ=\n"

	tests := []struct {
		name       string
		files      map[string]string
		missingDir bool
		wantErr    bool
		wantStdout string
		wantStderr string
	}{
		{
			name:       "valid go.sum files",
			files:      map[string]string{"go.sum": validLine + validMod},
			wantStdout: "OK: 1 go.sum file(s) validated",
		},
		{
			name: "skips git and node_modules directories",
			files: map[string]string{
				"go.sum":                  validLine,
				".git/go.sum":             "bad\n",
				"node_modules/pkg/go.sum": "bad\n",
				"submodule/go.sum":        validMod,
			},
			wantStdout: "OK: 2 go.sum file(s) validated",
		},
		{
			name:       "validates vendor go.sum and fails on bad line",
			files:      map[string]string{"vendor/go.sum": "bad\n"},
			wantErr:    true,
			wantStderr: "vendor/go.sum",
		},
		{
			name:       "invalid line fails with annotation",
			files:      map[string]string{"go.sum": validLine + "not a valid sum line\n"},
			wantErr:    true,
			wantStderr: "line",
		},
		{
			name:       "missing directory returns error",
			missingDir: true,
			wantErr:    true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if tc.missingDir {
				dir = filepath.Join(dir, "does-not-exist")
			} else {
				for rel, content := range tc.files {
					writeFile(t, dir, rel, content)
				}
			}

			rt, stdout, stderr := makeRT("")
			err := (&check.GoSumCmd{Dir: dir}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				if tc.wantStderr != "" {
					assert.Contains(t, stderr.String(), tc.wantStderr)
				}
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.wantStdout)
		})
	}
}

func TestCheckGoSumFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		missing bool
		wantBad []int
		wantErr bool
	}{
		{
			name:    "valid lines",
			content: "golang.org/x/text v0.3.0 h1:g61tztE5qeGQ89tm6NTjjM9VPIm088od1l6aSorWRWg=\n",
		},
		{
			name: "reports 1-based bad line numbers",
			content: "golang.org/x/text v0.3.0 h1:g61tztE5qeGQ89tm6NTjjM9VPIm088od1l6aSorWRWg=\n" +
				"bad line\n" +
				"golang.org/x/text v0.3.0/go.mod h1:NqM8EUOU14njkJ3fqMW+pc6Ldnwhi/IjpwHt7yyuwOQ=\n" +
				"another bad\n",
			wantBad: []int{2, 4},
		},
		{
			name:    "missing file returns error",
			missing: true,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			path := filepath.Join(t.TempDir(), "go.sum")
			if !tc.missing {
				require.NoError(t, os.WriteFile(path, []byte(tc.content), 0o600))
			}

			bad, err := check.CheckGoSumFile(path)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.wantBad, bad)
		})
	}
}

func TestChangesCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		commits       []map[string]string
		cmd           check.ChangesCmd
		wantErr       bool
		wantStdoutAll []string
		wantOutputAll []string
	}{
		{
			name: "always-true event forces filters and exclude-filters true",
			cmd: check.ChangesCmd{
				Event:            "push",
				AlwaysTrueEvents: []string{"push", "workflow_dispatch"},
				Filter:           []string{"docs=^docs/"},
				ExcludeFilter:    []string{"code=^docs/"},
			},
			wantStdoutAll: []string{"docs=true", "code=true"},
			wantOutputAll: []string{"docs=true\n", "code=true\n"},
		},
		{
			name: "pull_request evaluates filter and exclude-filter against git diff",
			commits: []map[string]string{
				{"docs/guide.md": "hello\n"},
				{"docs/guide.md": "hello world\n"},
			},
			cmd: check.ChangesCmd{
				Base:             "HEAD~1",
				Head:             "HEAD",
				Event:            "pull_request",
				AlwaysTrueEvents: []string{"push"},
				Filter:           []string{"docs=^docs/"},
				ExcludeFilter:    []string{"code=^docs/"},
			},
			wantStdoutAll: []string{"docs=true", "code=false"},
			wantOutputAll: []string{"docs=true\n", "code=false\n"},
		},
		{
			name: "exclude-filter returns true when non-matching file changed",
			commits: []map[string]string{
				{"main.go": "package main\n"},
				{"main.go": "package main\n// changed\n"},
			},
			cmd: check.ChangesCmd{
				Base:          "HEAD~1",
				Head:          "HEAD",
				Event:         "pull_request",
				Filter:        []string{"docs=^docs/"},
				ExcludeFilter: []string{"code=^docs/"},
			},
			wantOutputAll: []string{"docs=false\n", "code=true\n"},
		},
		{
			name: "invalid git ref returns error",
			cmd: check.ChangesCmd{
				Base:  "missing-base",
				Head:  "HEAD",
				Event: "pull_request",
			},
			wantErr: true,
		},
		{
			name: "invalid filter syntax returns error",
			commits: []map[string]string{
				{"a.txt": "1\n"},
				{"a.txt": "2\n"},
			},
			cmd: check.ChangesCmd{
				Base:   "HEAD~1",
				Head:   "HEAD",
				Filter: []string{"missing-equals"},
			},
			wantErr: true,
		},
		{
			name: "invalid filter regex returns error",
			commits: []map[string]string{
				{"a.txt": "1\n"},
				{"a.txt": "2\n"},
			},
			cmd: check.ChangesCmd{
				Base:   "HEAD~1",
				Head:   "HEAD",
				Filter: []string{"r=[bad"},
			},
			wantErr: true,
		},
		{
			name: "invalid exclude-filter syntax returns error",
			commits: []map[string]string{
				{"a.txt": "1\n"},
				{"a.txt": "2\n"},
			},
			cmd: check.ChangesCmd{
				Base:          "HEAD~1",
				Head:          "HEAD",
				ExcludeFilter: []string{"missing-equals"},
			},
			wantErr: true,
		},
		{
			name: "invalid exclude-filter regex returns error",
			commits: []map[string]string{
				{"a.txt": "1\n"},
				{"a.txt": "2\n"},
			},
			cmd: check.ChangesCmd{
				Base:          "HEAD~1",
				Head:          "HEAD",
				ExcludeFilter: []string{"r=[bad"},
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			if len(tc.commits) > 0 {
				initGitRepo(t, dir, tc.commits)
			}
			outPath := filepath.Join(dir, "out")
			rt, stdout, _ := makeRT(outPath)
			cmd := tc.cmd
			cmd.Dir = dir

			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			for _, want := range tc.wantStdoutAll {
				assert.Contains(t, stdout.String(), want)
			}
			data, err := os.ReadFile(outPath)
			require.NoError(t, err)
			for _, want := range tc.wantOutputAll {
				assert.Contains(t, string(data), want)
			}
		})
	}
}

func TestDockerfilesCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name              string
		files             map[string]string
		patterns          []string
		requireUser       string
		requireEntrypoint bool
		wantErr           bool
		wantStdout        string
		wantStderr        string
	}{
		{
			name:              "valid Dockerfile passes",
			files:             map[string]string{"Dockerfile.ok": "FROM scratch\nUSER 65532:65532\nENTRYPOINT [\"/app\"]\n"},
			patterns:          []string{"Dockerfile.ok"},
			requireUser:       "65532:65532",
			requireEntrypoint: true,
			wantStdout:        "OK: 1 Dockerfile(s) validated",
		},
		{
			name:              "missing USER and ENTRYPOINT fails",
			files:             map[string]string{"Dockerfile.bad": "FROM scratch\nCMD /app\n"},
			patterns:          []string{"Dockerfile.bad"},
			requireUser:       "65532:65532",
			requireEntrypoint: true,
			wantErr:           true,
			wantStderr:        "USER 65532:65532",
		},
		{
			name:              "glob expansion with empty require-user passes",
			files:             map[string]string{"Dockerfile.glob": "FROM scratch\nENTRYPOINT [\"/x\"]\n"},
			patterns:          []string{"Dockerfile.*"},
			requireUser:       "",
			requireEntrypoint: true,
			wantStdout:        "1 Dockerfile(s)",
		},
		{
			name:              "skipping entrypoint check passes with USER only",
			files:             map[string]string{"Dockerfile.user": "FROM scratch\nUSER 65532:65532\n"},
			patterns:          []string{"Dockerfile.user"},
			requireUser:       "65532:65532",
			requireEntrypoint: false,
			wantStdout:        "1 Dockerfile(s)",
		},
		{
			name:              "invalid glob returns error",
			patterns:          []string{"[bad"},
			requireUser:       "65532:65532",
			requireEntrypoint: true,
			wantErr:           true,
		},
		{
			name:              "missing file returns error",
			patterns:          []string{"Dockerfile.missing"},
			requireUser:       "65532:65532",
			requireEntrypoint: true,
			wantErr:           true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			for rel, content := range tc.files {
				writeFile(t, dir, rel, content)
			}
			var fullPatterns []string
			for _, p := range tc.patterns {
				if p == "[bad" {
					fullPatterns = append(fullPatterns, p)
				} else {
					fullPatterns = append(fullPatterns, filepath.Join(dir, p))
				}
			}

			rt, stdout, stderr := makeRT("")
			err := (&check.DockerfilesCmd{
				Files:             fullPatterns,
				RequireUser:       tc.requireUser,
				RequireEntrypoint: tc.requireEntrypoint,
			}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				if tc.wantStderr != "" {
					assert.Contains(t, stderr.String(), tc.wantStderr)
				}
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.wantStdout)
		})
	}
}
