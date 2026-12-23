package coverage_test

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
)

func TestWriteCobertura(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		directEmpty bool
		wantCovered int
		wantValid   int
		wantSub     string
	}{
		{
			name:        "empty stats formats zero counts cleanly",
			directEmpty: true,
			wantCovered: 0,
			wantValid:   0,
		},
		{
			name:        "clamps hits exceeding MaxInt32",
			wantCovered: 4,
			wantValid:   4,
			wantSub:     `hits="2147483647"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			cobPath := filepath.Join(dir, "cobertura.xml")
			if tc.directEmpty {
				f, err := os.Create(cobPath)
				require.NoError(t, err)
				require.NoError(t, coverage.WriteCobertura(f, nil, 0, 0))
				require.NoError(t, f.Close())
			} else {
				writeFile(t, dir, "go.mod", "module "+rootMod+"\n\ngo 1.24\n")
				writeFile(t, dir, "a/a.go", goA)
				pHuge := writeFile(t, dir, "huge.out", "mode: atomic\n"+rootMod+"/a/a.go:3.10,7.2 4 3000000000\n")
				rt, _, _ := makeRT("", "")
				require.NoError(t, (&coverage.ReportCmd{
					Profiles:  []string{pHuge},
					Root:      dir,
					Cobertura: cobPath,
					NoExclude: true,
				}).Run(rt))
			}

			data, err := os.ReadFile(cobPath)
			require.NoError(t, err)
			var doc struct {
				LinesCovered int `xml:"lines-covered,attr"`
				LinesValid   int `xml:"lines-valid,attr"`
			}
			require.NoError(t, xml.Unmarshal(data, &doc))
			assert.Equal(t, tc.wantCovered, doc.LinesCovered)
			assert.Equal(t, tc.wantValid, doc.LinesValid)
			if tc.wantSub != "" {
				assert.Contains(t, string(data), tc.wantSub)
			}
		})
	}
}
