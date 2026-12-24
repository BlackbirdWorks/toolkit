package release_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestVerifyFilesAndImages_ExtraPaths(t *testing.T) {

	dir := t.TempDir()
	okBin := filepath.Join(dir, "ok")
	failBin := filepath.Join(dir, "fail")
	badGH := filepath.Join(dir, "badgh")
	badJSONDocker := filepath.Join(dir, "baddocker")
	require.NoError(t, os.WriteFile(okBin, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755))
	require.NoError(t, os.WriteFile(failBin, []byte("#!/usr/bin/env bash\nexit 1\n"), 0o755))
	require.NoError(t, os.WriteFile(badGH, []byte("#!/usr/bin/env bash\necho 'not-a-version'\n"), 0o755))
	require.NoError(t, os.WriteFile(badJSONDocker, []byte("#!/usr/bin/env bash\necho '{bad'\n"), 0o755))

	a1 := []byte("archive-1")
	s1 := sha256.Sum256(a1)
	goodCS := fmt.Sprintf("%s  app.tar.gz\n", hex.EncodeToString(s1[:]))
	badCS := "0000000000000000000000000000000000000000000000000000000000000000  app.tar.gz\n"
	missingFileCS := fmt.Sprintf("%s  missing.tar.gz\n", hex.EncodeToString(s1[:]))

	csBody := goodCS
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/releases/1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":1,"assets":[{"id":1,"name":"app.tar.gz"},{"id":2,"name":"checksums.txt"},{"id":3,"name":"checksums.txt.sigstore.json"}]}`))
		case "/repos/o/r/releases/2":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":2,"assets":[{"id":1,"name":"app.tar.gz"}]}`))
		case "/repos/o/r/releases/assets/1":
			_, _ = w.Write(a1)
		case "/repos/o/r/releases/assets/2":
			_, _ = w.Write([]byte(csBody))
		case "/repos/o/r/releases/assets/3":
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	t.Run("invalid release-id and gh version checks", func(t *testing.T) {
		rt, _, _ := makeRT("", "", "")
		require.ErrorContains(t, (&release.VerifyFilesCmd{Repo: "o/r", ReleaseID: 0, Identity: "i", Issuer: "is", SourceDigest: "d"}).Run(rt), "positive integer")
		require.ErrorContains(t, (&release.VerifyFilesCmd{Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d", MinGHVersion: "2.0", GH: badGH}).Run(rt), "could not parse gh version")
		require.ErrorContains(t, (&release.VerifyFilesCmd{Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d", MinGHVersion: "bad", GH: okBin}).Run(rt), "could not parse gh version")
	})

	t.Run("verify-files checksum, expect, cosign, attestation failures and out-dir", func(t *testing.T) {
		// Sequential sub-assertions since csBody is mutated on local server.
		outDir := filepath.Join(t.TempDir(), "retained")
		rt, _, _ := makeRT("", "", "")
		err := (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d",
			Expect: []string{"*.zip"}, OutDir: outDir, Cosign: okBin, GH: okBin, APIURL: srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "missing expected file")
		_, sErr := os.Stat(filepath.Join(outDir, "app.tar.gz"))
		assert.NoError(t, sErr)

		err = (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d",
			Expect: []string{"a", "b"}, Cosign: okBin, GH: okBin, APIURL: srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "want at least 2")

		err = (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d",
			Cosign: failBin, GH: okBin, APIURL: srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "cosign verify-blob failed")

		err = (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d",
			Cosign: okBin, GH: failBin, APIURL: srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "no valid provenance attestation")

		err = (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 2, Identity: "i", Issuer: "is", SourceDigest: "d",
			Cosign: okBin, GH: okBin, APIURL: srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "open checksums.txt")

		csBody = badCS
		err = (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d",
			Cosign: okBin, GH: okBin, APIURL: srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "checksum mismatch")

		csBody = missingFileCS
		err = (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d",
			Cosign: okBin, GH: okBin, APIURL: srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "missing checksummed file")

		csBody = "\n"
		err = (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d",
			Cosign: okBin, GH: okBin, APIURL: srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "lists no files")
		csBody = goodCS
	})

	t.Run("verify-images error paths", func(t *testing.T) {
		rt, _, _ := makeRT("", "", "")
		badFile := filepath.Join(dir, "bad.json")
		require.NoError(t, os.WriteFile(badFile, []byte(`{nope`), 0o600))
		require.ErrorContains(t, (&release.VerifyImagesCmd{Repo: "o/r", Input: badFile, Identity: "i", Issuer: "is", SourceDigest: "d"}).Run(rt), "parse images JSON")

		emptyFile := filepath.Join(dir, "empty.json")
		require.NoError(t, os.WriteFile(emptyFile, []byte(`[]`), 0o600))
		require.ErrorContains(t, (&release.VerifyImagesCmd{Repo: "o/r", Input: emptyFile, Identity: "i", Issuer: "is", SourceDigest: "d"}).Run(rt), "no published image")

		imgFile := filepath.Join(dir, "img.json")
		require.NoError(t, os.WriteFile(imgFile, []byte(`[{"name":"ghcr.io/o/app","digest":"sha256:abc"}]`), 0o600))
		rt2, _, stderr2 := makeRT("", "", "")
		err := (&release.VerifyImagesCmd{
			Repo: "o/r", Input: imgFile, Identity: "i", Issuer: "is", SourceDigest: "d",
			Platforms: []string{"linux/amd64"}, Cosign: failBin, GH: failBin, Docker: failBin,
		}).Run(rt2)
		require.ErrorContains(t, err, "image verification failed")
		assert.Contains(t, stderr2.String(), "no valid cosign signature")
		assert.Contains(t, stderr2.String(), "no valid provenance attestation")
		assert.Contains(t, stderr2.String(), "could not inspect image index")

		rt3, _, stderr3 := makeRT("", "", "")
		err = (&release.VerifyImagesCmd{
			Repo: "o/r", Input: imgFile, Identity: "i", Issuer: "is", SourceDigest: "d",
			Platforms: []string{"linux/amd64"}, Cosign: okBin, GH: okBin, Docker: badJSONDocker,
		}).Run(rt3)
		require.Error(t, err)
		assert.Contains(t, stderr3.String(), "parse image index JSON")

		rt4, _, _ := makeRT("", "", "")
		require.ErrorContains(t, (&release.VerifyImagesCmd{
			Repo: "o/r", Input: imgFile, Identity: "i", Issuer: "is", SourceDigest: "d",
			MinGHVersion: "bad", GH: okBin,
		}).Run(rt4), "could not parse gh version")
	})

	t.Run("verify-files follows asset redirect and reports repo/release/download errors", func(t *testing.T) {
		var redirSrv *httptest.Server
		redirSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/o/r/releases/50":
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":50,"assets":[{"id":1,"name":"app.tar.gz"},{"id":2,"name":"checksums.txt"},{"id":3,"name":"checksums.txt.sigstore.json"}]}`))
			case "/repos/o/r/releases/assets/1":
				http.Redirect(w, r, redirSrv.URL+"/dl/app.tar.gz", http.StatusFound)
			case "/dl/app.tar.gz":
				_, _ = w.Write(a1)
			case "/repos/o/r/releases/assets/2":
				_, _ = w.Write([]byte(goodCS))
			case "/repos/o/r/releases/assets/3":
				_, _ = w.Write([]byte(`{}`))
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(redirSrv.Close)

		rt, stdout, _ := makeRT("", "", "")
		require.NoError(t, (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 50, Identity: "i", Issuer: "is", SourceDigest: "d",
			Cosign: okBin, GH: okBin, APIURL: redirSrv.URL,
		}).Run(rt))
		assert.Contains(t, stdout.String(), "verified 1 release file(s)")

		require.Error(t, (&release.VerifyFilesCmd{Repo: "bad", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d"}).Run(rt))
		require.ErrorContains(t, (&release.VerifyFilesCmd{Repo: "o/r", ReleaseID: 999, Identity: "i", Issuer: "is", SourceDigest: "d", APIURL: redirSrv.URL}).Run(rt), "fetch release 999")

		// Check two-part min-gh-version and non-numeric min-gh-version.
		v25 := filepath.Join(dir, "gh25")
		require.NoError(t, os.WriteFile(v25, []byte("#!/usr/bin/env bash\nif [[ \"$1\" == --version ]]; then echo 'gh version 2.50 (2025-01-01)'; fi\nexit 0\n"), 0o755))
		require.NoError(t, (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 50, Identity: "i", Issuer: "is", SourceDigest: "d",
			MinGHVersion: "2.50", Cosign: okBin, GH: v25, APIURL: redirSrv.URL,
		}).Run(rt))
		require.ErrorContains(t, (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 50, Identity: "i", Issuer: "is", SourceDigest: "d",
			MinGHVersion: "2.x", Cosign: okBin, GH: v25, APIURL: redirSrv.URL,
		}).Run(rt), "invalid --min-gh-version")
		require.ErrorContains(t, (&release.VerifyFilesCmd{
			Repo: "o/r", ReleaseID: 50, Identity: "i", Issuer: "is", SourceDigest: "d",
			MinGHVersion: "2.50.z", Cosign: okBin, GH: v25, APIURL: redirSrv.URL,
		}).Run(rt), "invalid --min-gh-version")
	})
}
