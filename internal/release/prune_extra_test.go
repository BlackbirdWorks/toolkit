package release_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestPruneAndPrebuilt_ExtraPaths(t *testing.T) {
	t.Parallel()

	t.Run("prune validation, keep-all, dry-run, filters, and delete-tags", func(t *testing.T) {
		t.Parallel()
		var deletedTag bool
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/o/r/releases":
				_, _ = w.Write([]byte(`[
					{"id":1,"tag_name":"v1.3.0","draft":false,"prerelease":false},
					{"id":2,"tag_name":"v1.2.0-rc.1","draft":false,"prerelease":true},
					{"id":3,"tag_name":"v1.2.0-draft","draft":true,"prerelease":false},
					{"id":4,"tag_name":"v1.1.0","draft":false,"prerelease":false}
				]`))
			case "DELETE /repos/o/r/releases/4":
				w.WriteHeader(http.StatusNoContent)
			case "DELETE /repos/o/r/git/refs/tags/v1.1.0":
				deletedTag = true
				w.WriteHeader(http.StatusNotFound)
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)

		rt, stdout, _ := makeRT("", "", "")
		require.ErrorContains(t, (&release.PruneCmd{Repo: "o/r", Keep: -1}).Run(rt), "--keep must be >= 0")
		require.Error(t, (&release.PruneCmd{Repo: "invalid", Keep: 1}).Run(rt))

		require.NoError(t, (&release.PruneCmd{Repo: "o/r", Keep: 5, APIURL: srv.URL}).Run(rt))
		assert.Contains(t, stdout.String(), "keeping all 2 release(s)")

		rt2, stdout2, _ := makeRT("", "", "")
		require.NoError(t, (&release.PruneCmd{
			Repo:               "o/r",
			Keep:               1,
			IncludeDrafts:      true,
			IncludePrereleases: true,
			DryRun:             true,
			APIURL:             srv.URL,
		}).Run(rt2))
		assert.Contains(t, stdout2.String(), "would delete release v1.2.0-rc.1")
		assert.Contains(t, stdout2.String(), "would delete release v1.2.0-draft")
		assert.Contains(t, stdout2.String(), "would delete release v1.1.0")

		rt3, stdout3, _ := makeRT("", "", "")
		require.NoError(t, (&release.PruneCmd{
			Repo:       "o/r",
			Keep:       1,
			DeleteTags: true,
			APIURL:     srv.URL,
		}).Run(rt3))
		assert.Contains(t, stdout3.String(), "deleted release v1.1.0")
		assert.True(t, deletedTag)
	})

	t.Run("export-binaries and import-binary edge cases", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		rt, stdout, _ := makeRT("", "", "")
		require.ErrorContains(t, (&release.ExportBinariesCmd{Dist: dir, Name: "app", Out: dir}).Run(rt), "at least one --triple")
		require.ErrorContains(t, (&release.ExportBinariesCmd{Dist: dir, Name: "app", Out: dir, Triples: []string{"x86_64-unknown-linux-gnu"}}).Run(rt), "no binary built")

		require.ErrorContains(t, (&release.ImportBinaryCmd{From: dir, Name: "app", TargetDir: dir, Args: []string{"zigbuild"}}).Run(rt), "no --target")
		require.ErrorContains(t, (&release.ImportBinaryCmd{From: dir, Name: "app", TargetDir: dir, Args: []string{"--target", "aarch64-unknown-linux-gnu.2.36"}}).Run(rt), "no prebuilt binary")

		srcDir := filepath.Join(dir, "from", "aarch64-unknown-linux-gnu")
		require.NoError(t, os.MkdirAll(srcDir, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(srcDir, "app"), []byte("bin"), 0o644))
		dstRoot := filepath.Join(dir, "target")
		require.NoError(t, (&release.ImportBinaryCmd{
			From:      filepath.Join(dir, "from"),
			Name:      "app",
			TargetDir: dstRoot,
			Args:      []string{"--", "zigbuild", "--target", "aarch64-unknown-linux-gnu.2.36"},
		}).Run(rt))
		assert.Contains(t, stdout.String(), "aarch64-unknown-linux-gnu:")
		info, err := os.Stat(filepath.Join(dstRoot, "aarch64-unknown-linux-gnu", "release", "app"))
		require.NoError(t, err)
		assert.NotZero(t, info.Mode()&0o111)
	})

	t.Run("API failures and semver reserve-range edge cases", func(t *testing.T) {
		t.Parallel()
		errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(errSrv.Close)
		rt, _, _ := makeRT("", "", "")

		require.Error(t, (&release.PruneCmd{Repo: "o/r", Keep: 1, APIURL: errSrv.URL}).Run(rt))
		require.Error(t, (&release.DraftIDCmd{Repo: "o/r", Tag: "v1.0.0", APIURL: errSrv.URL}).Run(rt))
		require.Error(t, (&release.PreflightCmd{Repo: "o/r", Tag: "v1.0.0", Commit: "abc", RequireCheck: "ci-ok", APIURL: errSrv.URL}).Run(rt))
		require.Error(t, (&release.PublishCmd{Repo: "o/r", Tag: "v1.0.0", Image: "ghcr.io/o/a@sha256:x", ReleaseID: 1, APIURL: errSrv.URL}).Run(rt))

		delFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`[{"id":1,"tag_name":"v1.0.0"},{"id":2,"tag_name":"v0.9.0"}]`))
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		t.Cleanup(delFailSrv.Close)
		require.ErrorContains(t, (&release.PruneCmd{Repo: "o/r", Keep: 1, APIURL: delFailSrv.URL}).Run(rt), "delete release v0.9.0")

		_, err := release.ParseReserveRange("bad")
		require.Error(t, err)
		_, err = release.ParseReserveRange("v1.x.0")
		require.Error(t, err)
		rr, err := release.ParseReserveRange("v1.0.x")
		require.NoError(t, err)
		vMatch, _ := release.ParseStable("v1.0.5")
		vOtherMajor, _ := release.ParseStable("v2.0.5")
		vOtherMinor, _ := release.ParseStable("v1.2.5")
		assert.True(t, rr.Matches(vMatch))
		assert.False(t, rr.Matches(vOtherMajor))
		assert.False(t, rr.Matches(vOtherMinor))
	})
}
