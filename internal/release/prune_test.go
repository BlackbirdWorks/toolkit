package release_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestPruneCmd(t *testing.T) {
	t.Parallel()

	var deleted []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/o/r/releases":
			_, _ = w.Write([]byte(`[
				{"id":1,"tag_name":"v1.3.0","draft":false,"prerelease":false},
				{"id":2,"tag_name":"v1.3.1-rc.1","draft":false,"prerelease":true},
				{"id":3,"tag_name":"v1.2.0","draft":false,"prerelease":false},
				{"id":4,"tag_name":"v1.1.0","draft":false,"prerelease":false},
				{"id":5,"tag_name":"v1.4.0","draft":true,"prerelease":false}
			]`))
		case "DELETE /repos/o/r/releases/4":
			deleted = append(deleted, "rel-4")
			w.WriteHeader(http.StatusNoContent)
		case "DELETE /repos/o/r/git/refs/tags/v1.1.0":
			deleted = append(deleted, "tag-v1.1.0")
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	rt, stdout, _ := makeRT("", "", "")
	err := (&release.PruneCmd{
		Repo:       "o/r",
		Keep:       2,
		DeleteTags: true,
		APIURL:     srv.URL,
	}).Run(rt)
	require.NoError(t, err)
	assert.Equal(t, []string{"rel-4", "tag-v1.1.0"}, deleted)
	assert.Contains(t, stdout.String(), "deleted release v1.1.0")
}
