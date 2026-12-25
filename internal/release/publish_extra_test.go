package release_test

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func TestPreflightDraftIDAndPublish_ExtraPaths(t *testing.T) {
	t.Run("preflight require-head require-tag-absent already-published and missing-check", func(t *testing.T) {
		repo := initRepo(t)
		head := runGit(t, repo, "rev-parse", "HEAD")
		runGit(t, repo, "tag", "v0.1.0")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/repos/o/r/releases/tags/v0.1.0":
				_, _ = w.Write([]byte(`{"tag_name":"v0.1.0"}`))
			case "/repos/o/r/commits/" + head + "/check-runs":
				_, _ = w.Write([]byte(`{"check_runs":[]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		rt, _, _ := makeRT("", "", "")
		require.NoError(t, (&release.PreflightCmd{Repo: "o/r", Tag: "v9.9.9", Commit: head, RequireHead: true, RequireTagAbsent: true, Dir: repo}).Run(rt))
		require.ErrorContains(t, (&release.PreflightCmd{Repo: "o/r", Tag: "v9.9.9", Commit: "deadbeef", RequireHead: true, Dir: repo}).Run(rt), "expected planned commit")
		require.ErrorContains(t, (&release.PreflightCmd{Repo: "o/r", Tag: "v0.1.0", Commit: head, RequireTagAbsent: true, Dir: repo}).Run(rt), "already exists")
		require.ErrorContains(t, (&release.PreflightCmd{Repo: "o/r", Tag: "v0.1.0", Commit: head, RequireUnpublished: true, APIURL: srv.URL}).Run(rt), "already published")
		require.ErrorContains(t, (&release.PreflightCmd{Repo: "o/r", Tag: "v9.9.9", Commit: head, RequireCheck: "ci-ok", APIURL: srv.URL}).Run(rt), "is 'missing'")
		require.Error(t, (&release.PreflightCmd{Repo: "invalid", Tag: "v1.0.0", Commit: head}).Run(rt))
	})

	t.Run("draft-id zero drafts and bad repo", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[]`))
		}))
		t.Cleanup(srv.Close)

		rt, _, _ := makeRT("", "", "")
		require.ErrorContains(t, (&release.DraftIDCmd{Repo: "o/r", Tag: "v1.0.0", APIURL: srv.URL}).Run(rt), "found 0")
		require.Error(t, (&release.DraftIDCmd{Repo: "bad", Tag: "v1.0.0"}).Run(rt))
	})

	t.Run("publish prerelease not-latest and validation/docker failures", func(t *testing.T) {
		dir := t.TempDir()
		okDocker := filepath.Join(dir, "okdocker")
		failDocker := filepath.Join(dir, "faildocker")
		testhelpers.WriteExec(t, okDocker, "#!/usr/bin/env bash\nexit 0\n")
		testhelpers.WriteExec(t, failDocker, "#!/usr/bin/env bash\nexit 1\n")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /orgs/custom-org/packages/container/custom-pkg/versions":
				_, _ = w.Write([]byte(`[]`))
			case "PATCH /repos/o/r/releases/15":
				_, _ = w.Write([]byte(`{"id":15,"html_url":"https://github.com/o/r/releases/tag/v1.0.0-rc.1"}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		rt, stdout, _ := makeRT("", "", "")
		require.ErrorContains(t, (&release.PublishCmd{Repo: "o/r", Tag: "v1.0.0", Image: "ghcr.io/o/app@sha256:x", ReleaseID: 0}).Run(rt), "positive integer")
		require.ErrorContains(t, (&release.PublishCmd{Repo: "o/r", Tag: "v1.0.0", Image: "ghcr.io/o/app:latest", ReleaseID: 1}).Run(rt), "must be name@sha256")

		err := (&release.PublishCmd{
			Repo: "o/r", Owner: "custom-org", Package: "custom-pkg", Tag: "v1.0.0-rc.1",
			Image: "ghcr.io/custom-org/custom-pkg@sha256:" + strings.Repeat("b", 64), ReleaseID: 15,
			Docker: okDocker, APIURL: srv.URL,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "(not latest)")

		err = (&release.PublishCmd{
			Repo: "o/r", Owner: "custom-org", Package: "custom-pkg", Tag: "v1.0.0-rc.1",
			Image: "ghcr.io/custom-org/custom-pkg@sha256:" + strings.Repeat("b", 64), ReleaseID: 15,
			Docker: failDocker, APIURL: srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "set version tag")
	})
}
