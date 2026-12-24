package check_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/check"
)

func TestSarifNormalize(t *testing.T) {
	t.Parallel()

	raw := `{
		"version": "2.1.0",
		"runs": [{
			"results": [{
				"ruleId": "GO-1",
				"stacks": [{"message": {"text": "a"}}, {"message": {"text": "a"}}, {"message": {"text": "b"}}]
			}, {
				"ruleId": "GO-2",
				"locations": [{"physicalLocation": {"artifactLocation": {"uri": "main.go"}, "region": {"startLine": 5}}}]
			}]
		}]
	}`

	dir := t.TempDir()
	in := filepath.Join(dir, "raw.sarif")
	out := filepath.Join(dir, "out.sarif")
	require.NoError(t, os.WriteFile(in, []byte(raw), 0o600))

	rt, _, _ := makeRT("")
	err := (&check.SarifNormalizeCmd{Input: in, Output: out, DefaultURI: "go.mod", DefaultLine: 1}).Run(rt)
	require.NoError(t, err)

	data, rErr := os.ReadFile(out)
	require.NoError(t, rErr)
	var doc struct {
		Runs []struct {
			Results []struct {
				Stacks    []any `json:"stacks"`
				Locations []struct {
					PhysicalLocation struct {
						ArtifactLocation struct {
							URI string `json:"uri"`
						} `json:"artifactLocation"`
						Region struct {
							StartLine int `json:"startLine"`
						} `json:"region"`
					} `json:"physicalLocation"`
				} `json:"locations"`
			} `json:"results"`
		} `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(data, &doc))
	assert.Len(t, doc.Runs[0].Results[0].Stacks, 2)
	require.Len(t, doc.Runs[0].Results[0].Locations, 1)
	assert.Equal(t, "go.mod", doc.Runs[0].Results[0].Locations[0].PhysicalLocation.ArtifactLocation.URI)
	assert.Equal(t, 1, doc.Runs[0].Results[0].Locations[0].PhysicalLocation.Region.StartLine)
	assert.Equal(t, "main.go", doc.Runs[0].Results[1].Locations[0].PhysicalLocation.ArtifactLocation.URI)

	// Invalid JSON returns error.
	bad := filepath.Join(dir, "bad.sarif")
	require.NoError(t, os.WriteFile(bad, []byte("{bad"), 0o600))
	require.Error(t, (&check.SarifNormalizeCmd{Input: bad}).Run(rt))
}
