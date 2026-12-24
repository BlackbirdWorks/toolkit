package release_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestPreflightDraftIDAndPublish(t *testing.T) {
	t.Parallel()

	t.Run("preflight checks unpublished check-run and HEAD", func(t *testing.T) {
		t.Parallel()
		dir := initRepo(t)
		sha, _ := os.ReadFile(filepath.Join(dir, ".git/HEAD"))
		_ = sha
		var checkConclusion = "success"
		var releaseStatus = http.StatusNotFound
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/o/r/releases/tags/v1.2.3":
				w.WriteHeader(releaseStatus)
				_, _ = w.Write([]byte(`{"tag_name":"v1.2.3"}`))
			case "/repos/o/r/commits/abc12345/check-runs":
				_, _ = w.Write([]byte(`{"check_runs":[{"name":"ci-ok","conclusion":"` + checkConclusion + `"}]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		rt, stdout, _ := makeRT("", "", "")
		err := (&release.PreflightCmd{
			Repo:               "o/r",
			Tag:                "v1.2.3",
			Commit:             "abc12345",
			RequireUnpublished: true,
			RequireCheck:       "ci-ok",
			APIURL:             srv.URL,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "v1.2.3 has no published release")
		assert.Contains(t, stdout.String(), "ci-ok succeeded on abc1234")

		// Non-404 API error fails instead of treating as unpublished.
		releaseStatus = http.StatusInternalServerError
		require.ErrorContains(t, (&release.PreflightCmd{
			Repo:               "o/r",
			Tag:                "v1.2.3",
			Commit:             "abc12345",
			RequireUnpublished: true,
			APIURL:             srv.URL,
		}).Run(rt), "cannot read release")

		// Non-success check fails and names conclusion.
		releaseStatus = http.StatusNotFound
		checkConclusion = "failure"
		require.ErrorContains(t, (&release.PreflightCmd{
			Repo:         "o/r",
			Tag:          "v1.2.3",
			Commit:       "abc12345",
			RequireCheck: "ci-ok",
			APIURL:       srv.URL,
		}).Run(rt), "ci-ok is 'failure'")
	})

	t.Run("draft-id requires exactly one draft", func(t *testing.T) {
		t.Parallel()
		body := `[{"id":11,"tag_name":"v1.2.3","draft":true},{"id":12,"tag_name":"v1.2.3","draft":false}]`
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(srv.Close)

		dir := t.TempDir()
		out := filepath.Join(dir, "gh.out")
		rt, stdout, _ := makeRT("", out, "")
		require.NoError(t, (&release.DraftIDCmd{Repo: "o/r", Tag: "v1.2.3", APIURL: srv.URL}).Run(rt))
		assert.Contains(t, stdout.String(), "release-id=11")

		body = `[{"id":11,"tag_name":"v1.2.3","draft":true},{"id":12,"tag_name":"v1.2.3","draft":true}]`
		require.ErrorContains(t, (&release.DraftIDCmd{Repo: "o/r", Tag: "v1.2.3", APIURL: srv.URL}).Run(rt), "found 2")
	})

	t.Run("publish tags version first moving tags second and publishes draft last", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		callLog := filepath.Join(dir, "order.log")
		fakeDocker := filepath.Join(dir, "docker")
		require.NoError(t, os.WriteFile(fakeDocker, []byte("#!/usr/bin/env bash\necho \"docker $*\" >> "+callLog+"\nexit 0\n"), 0o755))

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /orgs/o/packages/container/app/versions":
				_, _ = w.Write([]byte(`[{"id":1,"name":"sha256:` + strings.Repeat("a", 64) + `","metadata":{"container":{"tags":["staging-1.2.3-9","v1.2.2"]}}}]`))
			case "PATCH /repos/o/r/releases/11":
				_ = os.WriteFile(callLog, append(mustRead(callLog), []byte("patch-release\n")...), 0o600)
				_, _ = w.Write([]byte(`{"id":11,"html_url":"https://github.com/o/r/releases/tag/v1.2.3"}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		rt, stdout, _ := makeRT("", "", "")
		err := (&release.PublishCmd{
			Repo:        "o/r",
			Tag:         "v1.2.3",
			Image:       "ghcr.io/o/app@sha256:" + strings.Repeat("a", 64),
			ReleaseID:   11,
			RequiredTag: "staging-1.2.3-9",
			Docker:      fakeDocker,
			APIURL:      srv.URL,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "tags: v1.2.3 v1.2 v1 latest")
		assert.Contains(t, stdout.String(), "published https://github.com/o/r/releases/tag/v1.2.3 (latest)")

		logText := string(mustRead(callLog))
		lines := strings.Split(strings.TrimSpace(logText), "\n")
		require.Len(t, lines, 3)
		assert.Contains(t, lines[0], "--tag ghcr.io/o/app:v1.2.3")
		assert.Contains(t, lines[1], "--tag ghcr.io/o/app:v1.2")
		assert.Contains(t, lines[1], "--tag ghcr.io/o/app:latest")
		assert.Equal(t, "patch-release", lines[2])
	})
}

func mustRead(p string) []byte {
	b, _ := os.ReadFile(p)
	return b
}
