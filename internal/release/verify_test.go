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

func TestVerifyFilesAndImages(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fakeCosign := filepath.Join(dir, "cosign")
	fakeGH := filepath.Join(dir, "gh")
	fakeDocker := filepath.Join(dir, "docker")
	require.NoError(t, os.WriteFile(fakeCosign, []byte("#!/usr/bin/env bash\nexit 0\n"), 0o755))
	require.NoError(t, os.WriteFile(fakeGH, []byte("#!/usr/bin/env bash\nif [[ \"$1\" == --version ]]; then echo 'gh version 2.65.0 (2025-01-01)'; fi\nexit 0\n"), 0o755))
	require.NoError(t, os.WriteFile(fakeDocker, []byte(`#!/usr/bin/env bash
echo '{"manifests":[{"platform":{"os":"linux","architecture":"amd64"}},{"platform":{"os":"linux","architecture":"arm64"}}]}'
`), 0o755))

	a1 := []byte("archive-amd64")
	a2 := []byte("archive-arm64")
	s1 := sha256.Sum256(a1)
	s2 := sha256.Sum256(a2)
	checksums := fmt.Sprintf("%s  app_Linux_x86_64.tar.gz\n%s  app_Linux_arm64.tar.gz\n",
		hex.EncodeToString(s1[:]), hex.EncodeToString(s2[:]))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/o/r/releases/77":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":77,"draft":true,
				"assets":[
					{"id":1,"name":"app_Linux_x86_64.tar.gz"},
					{"id":2,"name":"app_Linux_arm64.tar.gz"},
					{"id":3,"name":"checksums.txt"},
					{"id":4,"name":"checksums.txt.sigstore.json"}
				]
			}`))
		case "/repos/o/r/releases/assets/1":
			_, _ = w.Write(a1)
		case "/repos/o/r/releases/assets/2":
			_, _ = w.Write(a2)
		case "/repos/o/r/releases/assets/3":
			_, _ = w.Write([]byte(checksums))
		case "/repos/o/r/releases/assets/4":
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	t.Run("verify-files succeeds with matching checksums signature and attestations", func(t *testing.T) {
		t.Parallel()
		rt, stdout, _ := makeRT("", "", "")
		err := (&release.VerifyFilesCmd{
			Repo:         "o/r",
			ReleaseID:    77,
			Identity:     "id",
			Issuer:       "https://token.actions.githubusercontent.com",
			SourceRef:    "refs/heads/main",
			SourceDigest: "abc",
			Expect:       []string{"*Linux_x86_64.tar.gz", "*Linux_arm64.tar.gz"},
			MinGHVersion: "2.50.0",
			Cosign:       fakeCosign,
			GH:           fakeGH,
			APIURL:       srv.URL,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "verified 2 release file(s)")
	})

	t.Run("verify-files refuses older gh version", func(t *testing.T) {
		t.Parallel()
		rt, _, _ := makeRT("", "", "")
		err := (&release.VerifyFilesCmd{
			Repo:         "o/r",
			ReleaseID:    77,
			Identity:     "id",
			Issuer:       "iss",
			SourceDigest: "abc",
			MinGHVersion: "9.0.0",
			Cosign:       fakeCosign,
			GH:           fakeGH,
			APIURL:       srv.URL,
		}).Run(rt)
		require.ErrorContains(t, err, "older than 9.0.0")
	})

	t.Run("verify-images checks all images and platforms", func(t *testing.T) {
		t.Parallel()
		imgFile := filepath.Join(dir, "images.json")
		require.NoError(t, os.WriteFile(imgFile, []byte(`[{"name":"ghcr.io/o/app","digest":"sha256:`+hex.EncodeToString(s1[:])+`"}]`), 0o600))
		rt, stdout, _ := makeRT("", "", "")
		err := (&release.VerifyImagesCmd{
			Repo:         "o/r",
			Input:        imgFile,
			Identity:     "id",
			Issuer:       "iss",
			SourceDigest: "abc",
			Platforms:    []string{"linux/amd64", "linux/arm64"},
			MinGHVersion: "2.50.0",
			Cosign:       fakeCosign,
			GH:           fakeGH,
			Docker:       fakeDocker,
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "verified 1 image(s)")

		// Missing platform fails.
		err = (&release.VerifyImagesCmd{
			Repo:         "o/r",
			Input:        imgFile,
			Identity:     "id",
			Issuer:       "iss",
			SourceDigest: "abc",
			Platforms:    []string{"linux/s390x"},
			Cosign:       fakeCosign,
			GH:           fakeGH,
			Docker:       fakeDocker,
		}).Run(rt)
		require.Error(t, err)
	})
}
