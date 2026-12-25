package release_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

// releaseServer serves release 1 whose only asset is checksums.txt with the given content.
func releaseServer(t *testing.T, checksums string, assetStatus int) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/releases/1"):
			_, _ = w.Write([]byte(`{"id":1,"assets":[{"id":7,"name":"checksums.txt"}]}`))
		case strings.HasSuffix(r.URL.Path, "/releases/assets/7"):
			w.WriteHeader(assetStatus)
			_, _ = w.Write([]byte(checksums))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestVerifyFilesBrokenRelease(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		change    func(t *testing.T, c *release.VerifyFilesCmd)
		checksums string
		status    int
		wantErr   string
	}{
		{
			name: "not a repository name", wantErr: "owner/",
			change: func(_ *testing.T, c *release.VerifyFilesCmd) { c.Repo = "nothing" },
		},
		{
			name: "no such release", wantErr: "fetch release 2",
			change: func(_ *testing.T, c *release.VerifyFilesCmd) { c.ReleaseID = 2 },
		},
		{name: "asset cannot be downloaded", status: http.StatusInternalServerError, wantErr: "download asset"},
		{
			name: "output directory is a file", wantErr: "not a directory",
			change: func(t *testing.T, c *release.VerifyFilesCmd) {
				t.Helper()
				c.OutDir = filepath.Join(t.TempDir(), "file")
				require.NoError(t, os.WriteFile(c.OutDir, nil, 0o644))
			},
		},
		{
			name: "asset name taken by a directory", wantErr: "is a directory",
			change: func(t *testing.T, c *release.VerifyFilesCmd) {
				t.Helper()
				c.OutDir = t.TempDir()
				require.NoError(t, os.Mkdir(filepath.Join(c.OutDir, "checksums.txt"), 0o755))
			},
		},
		{name: "no file listed", wantErr: "lists no files"},
		{
			name: "listed file missing", checksums: strings.Repeat("0", 64) + "  app\n",
			wantErr: "missing checksummed file app",
		},
		{
			name: "wrong checksum", checksums: strings.Repeat("0", 64) + "  checksums.txt\n",
			wantErr: "checksum mismatch",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status := tc.status
			if status == 0 {
				status = http.StatusOK
			}
			cmd := &release.VerifyFilesCmd{
				Repo: "o/r", ReleaseID: 1, Identity: "i", Issuer: "is", SourceDigest: "d",
				APIURL: releaseServer(t, tc.checksums, status),
			}
			if tc.change != nil {
				tc.change(t, cmd)
			}
			rt, _, _ := makeRT("", "", "")
			require.ErrorContains(t, cmd.Run(rt), tc.wantErr)
		})
	}
}
