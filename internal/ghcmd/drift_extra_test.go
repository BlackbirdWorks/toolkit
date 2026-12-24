package ghcmd_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/ghcmd"
)

func TestDriftCmd_ExtraPaths(t *testing.T) {
	t.Parallel()

	t.Run("check mode writes changed true without failing", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		gen := filepath.Join(dir, "gen.txt")
		require.NoError(t, os.WriteFile(gen, []byte("new"), 0o600))
		out := filepath.Join(dir, "gh.out")
		rt, stdout := makeRT("")
		rt.LookupEnv = func(k string) (string, bool) {
			if k == "GITHUB_OUTPUT" {
				return out, true
			}
			return "", false
		}
		err := (&ghcmd.DriftCmd{Mode: "check", Files: []string{filepath.Join(dir, "missing.txt") + "=" + gen}}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "changed=true")
		ghOut, rErr := os.ReadFile(out)
		require.NoError(t, rErr)
		assert.Contains(t, string(ghOut), "changed=true")
	})

	t.Run("detects drift via git diff --paths", func(t *testing.T) {
		t.Parallel()
		repo := t.TempDir()
		git := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
			cmd.Env = append(os.Environ(),
				"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
				"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
			)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "git %v: %s", args, string(out))
		}
		git("init", "-b", "main")
		require.NoError(t, os.WriteFile(filepath.Join(repo, "doc.md"), []byte("v1\n"), 0o600))
		git("add", "doc.md")
		git("commit", "-m", "init")
		require.NoError(t, os.WriteFile(filepath.Join(repo, "doc.md"), []byte("v2\n"), 0o600))

		rt, _ := makeRT("")
		err := (&ghcmd.DriftCmd{Mode: "fail", Dir: repo, Paths: []string{"doc.md"}}).Run(rt)
		require.ErrorContains(t, err, "doc.md")
	})

	t.Run("validation and input errors", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a := filepath.Join(dir, "a.txt")
		b := filepath.Join(dir, "b.txt")
		require.NoError(t, os.WriteFile(a, []byte("1"), 0o600))
		require.NoError(t, os.WriteFile(b, []byte("2"), 0o600))

		cases := []struct {
			name    string
			cmd     ghcmd.DriftCmd
			wantSub string
		}{
			{name: "bad file spec", cmd: ghcmd.DriftCmd{Mode: "fail", Files: []string{"no-equals"}}, wantSub: "invalid --file"},
			{name: "missing generated file", cmd: ghcmd.DriftCmd{Mode: "fail", Files: []string{a + "=" + filepath.Join(dir, "nope")}}, wantSub: "read generated file"},
			{name: "pr missing repo/branch", cmd: ghcmd.DriftCmd{Mode: "pr", Files: []string{a + "=" + b}}, wantSub: "requires --repo and --branch"},
			{name: "pr missing body file", cmd: ghcmd.DriftCmd{Mode: "pr", Repo: "o/r", Branch: "b", BodyFile: filepath.Join(dir, "nobod"), Files: []string{a + "=" + b}}, wantSub: "read --body-file"},
			{name: "unknown mode", cmd: ghcmd.DriftCmd{Mode: "bogus", Files: []string{a + "=" + b}}, wantSub: "unknown --mode"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				rt, _ := makeRT("")
				c := tc.cmd
				require.ErrorContains(t, c.Run(rt), tc.wantSub)
			})
		}
	})

	t.Run("pr mode updates existing PR and handles graphql errors", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a := filepath.Join(dir, "gen.txt")
		b := filepath.Join(dir, "new.txt")
		bodyFile := filepath.Join(dir, "body.md")
		require.NoError(t, os.WriteFile(a, []byte("old"), 0o600))
		require.NoError(t, os.WriteFile(b, []byte("new"), 0o600))
		require.NoError(t, os.WriteFile(bodyFile, []byte("updated body"), 0o600))

		gqlStatus := http.StatusOK
		gqlBody := `{"data":{"createCommitOnBranch":{"commit":{"oid":"3333333333333333333333333333333333333333"}}}}`
		var edited bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/o/r/pulls":
				_, _ = w.Write([]byte(`[{"number":9}]`))
			case "GET /repos/o/r/git/ref/heads/auto/drift":
				_, _ = w.Write([]byte(`{"object":{"sha":"1111111111111111111111111111111111111111"}}`))
			case "POST /graphql":
				w.WriteHeader(gqlStatus)
				_, _ = w.Write([]byte(gqlBody))
			case "PATCH /repos/o/r/pulls/9":
				edited = true
				_, _ = w.Write([]byte(`{"number":9}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		rt, stdout := makeRT("")
		err := (&ghcmd.DriftCmd{
			Mode:          "pr",
			Files:         []string{a + "=" + b},
			Repo:          "o/r",
			Branch:        "auto/drift",
			CommitMessage: "body text",
			BodyFile:      bodyFile,
			APIURL:        srv.URL,
			GraphQLURL:    srv.URL + "/graphql",
		}).Run(rt)
		require.NoError(t, err)
		assert.True(t, edited)
		assert.Contains(t, stdout.String(), "updated drift PR #9")

		gqlStatus = http.StatusBadGateway
		gqlBody = "boom"
		err = (&ghcmd.DriftCmd{
			Mode:       "pr",
			Files:      []string{a + "=" + b},
			Repo:       "o/r",
			Branch:     "auto/drift",
			APIURL:     srv.URL,
			GraphQLURL: srv.URL + "/graphql",
		}).Run(rt)
		require.ErrorContains(t, err, "HTTP 502")

		gqlStatus = http.StatusOK
		gqlBody = `{"data":{"createCommitOnBranch":{"commit":{"oid":""}}}}`
		err = (&ghcmd.DriftCmd{
			Mode:       "pr",
			Files:      []string{a + "=" + b},
			Repo:       "o/r",
			Branch:     "auto/drift",
			APIURL:     srv.URL,
			GraphQLURL: srv.URL + "/graphql",
		}).Run(rt)
		require.ErrorContains(t, err, "empty commit oid")
	})

	t.Run("pr mode deletes stale branch without PR, derives graphql URL, and sends token", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a := filepath.Join(dir, "gen.txt")
		b := filepath.Join(dir, "new.txt")
		require.NoError(t, os.WriteFile(a, []byte("old"), 0o600))
		require.NoError(t, os.WriteFile(b, []byte("new"), 0o600))

		var deletedRef, gotAuth bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/o/r/pulls":
				_, _ = w.Write([]byte(`[]`))
			case "GET /repos/o/r/git/ref/heads/auto/stale":
				_, _ = w.Write([]byte(`{"object":{"sha":"1111111111111111111111111111111111111111"}}`))
			case "DELETE /repos/o/r/git/refs/heads/auto/stale":
				deletedRef = true
				w.WriteHeader(http.StatusNoContent)
			case "GET /repos/o/r/git/ref/heads/main":
				_, _ = w.Write([]byte(`{"object":{"sha":"2222222222222222222222222222222222222222"}}`))
			case "POST /repos/o/r/git/refs":
				_, _ = w.Write([]byte(`{"ref":"refs/heads/auto/stale"}`))
			case "POST /graphql":
				gotAuth = r.Header.Get("Authorization") != ""
				_, _ = w.Write([]byte(`{"data":{"createCommitOnBranch":{"commit":{"oid":"3333333333333333333333333333333333333333"}}}}`))
			case "POST /repos/o/r/pulls":
				_, _ = w.Write([]byte(`{"number":15}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		rt, stdout := makeRT("")
		rt.LookupEnv = func(k string) (string, bool) {
			if k == "GH_TOKEN" {
				return "placeholder-not-a-secret", true
			}
			return "", false
		}
		err := (&ghcmd.DriftCmd{
			Mode:   "pr",
			Files:  []string{a + "=" + b},
			Repo:   "o/r",
			Base:   "main",
			Branch: "auto/stale",
			APIURL: srv.URL,
		}).Run(rt)
		require.NoError(t, err)
		assert.True(t, deletedRef)
		assert.True(t, gotAuth)
		assert.Contains(t, stdout.String(), "created drift PR #15")

		// Invalid git repo path fails cleanly.
		require.ErrorContains(t, (&ghcmd.DriftCmd{Mode: "fail", Dir: dir, Paths: []string{"x.txt"}}).Run(rt), "git diff")
		require.Error(t, (&ghcmd.DriftCmd{Mode: "pr", Files: []string{a + "=" + b}, Repo: "badrepo", Branch: "b"}).Run(rt))
	})
}
