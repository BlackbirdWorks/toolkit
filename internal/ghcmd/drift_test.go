package ghcmd_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/ghcmd"
)

func TestDriftCmd(t *testing.T) {
	t.Parallel()

	t.Run("no drift returns ok", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a := filepath.Join(dir, "a.txt")
		b := filepath.Join(dir, "b.txt")
		require.NoError(t, os.WriteFile(a, []byte("same"), 0o600))
		require.NoError(t, os.WriteFile(b, []byte("same"), 0o600))
		rt, stdout := makeRT("")
		err := (&ghcmd.DriftCmd{Mode: "fail", Files: []string{a + "=" + b}}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "changed=false")
	})

	t.Run("fail mode returns error on drift", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a := filepath.Join(dir, "a.txt")
		b := filepath.Join(dir, "b.txt")
		require.NoError(t, os.WriteFile(a, []byte("old"), 0o600))
		require.NoError(t, os.WriteFile(b, []byte("new"), 0o600))
		rt, _ := makeRT("")
		err := (&ghcmd.DriftCmd{Mode: "fail", Files: []string{a + "=" + b}}).Run(rt)
		require.ErrorContains(t, err, "drift detected")
	})

	t.Run("pr mode commits via graphql creates PR and dispatches workflow", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		a := filepath.Join(dir, "gen.txt")
		b := filepath.Join(dir, "new.txt")
		require.NoError(t, os.WriteFile(a, []byte("old"), 0o600))
		require.NoError(t, os.WriteFile(b, []byte("new"), 0o600))

		var dispatched, createdPR, gqlCalled bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/o/r/pulls":
				_, _ = w.Write([]byte(`[]`))
			case "GET /repos/o/r/git/ref/heads/auto/drift":
				w.WriteHeader(http.StatusNotFound)
			case "GET /repos/o/r/git/ref/heads/main":
				_, _ = w.Write([]byte(`{"object":{"sha":"1111111111111111111111111111111111111111"}}`))
			case "POST /repos/o/r/git/refs":
				_, _ = w.Write([]byte(`{"ref":"refs/heads/auto/drift"}`))
			case "POST /graphql":
				gqlCalled = true
				_, _ = w.Write([]byte(`{"data":{"createCommitOnBranch":{"commit":{"oid":"2222222222222222222222222222222222222222"}}}}`))
			case "POST /repos/o/r/pulls":
				createdPR = true
				_, _ = w.Write([]byte(`{"number":12}`))
			case "POST /repos/o/r/actions/workflows/ci.yml/dispatches":
				dispatched = true
				w.WriteHeader(http.StatusNoContent)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		rt, stdout := makeRT("")
		err := (&ghcmd.DriftCmd{
			Mode:             "pr",
			Files:            []string{a + "=" + b},
			Repo:             "o/r",
			Base:             "main",
			Branch:           "auto/drift",
			Title:            "chore: update",
			DispatchWorkflow: "ci.yml",
			APIURL:           srv.URL,
			GraphQLURL:       srv.URL + "/graphql",
		}).Run(rt)
		require.NoError(t, err)
		assert.True(t, gqlCalled)
		assert.True(t, createdPR)
		assert.True(t, dispatched)
		assert.Contains(t, stdout.String(), "created drift PR #12")
	})
}
