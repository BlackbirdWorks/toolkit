package coverage_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
)

func TestLCOVMergeCounts(t *testing.T) {
	t.Parallel()

	const full = "SF:a.rs\nDA:461,18446744073709551615\nLF:1\nLH:1\nend_of_record\n"

	tests := []struct {
		name    string
		inputs  []string
		want    string
		wantErr string
	}{
		{
			name:   "maximum unsigned count is kept unchanged",
			inputs: []string{full},
			want:   full,
		},
		{
			name:   "count above the signed maximum is added exactly",
			inputs: []string{"SF:a.rs\nDA:1,9223372036854775808\nend_of_record\n", "SF:a.rs\nDA:1,2\nend_of_record\n"},
			want:   "SF:a.rs\nDA:1,9223372036854775810\nLF:1\nLH:1\nend_of_record\n",
		},
		{
			name:   "sum across files stops at the maximum",
			inputs: []string{full, "SF:a.rs\nDA:461,5\nend_of_record\n"},
			want:   full,
		},
		{
			name:   "sum within one file stops at the maximum",
			inputs: []string{full + full},
			want:   full,
		},
		{
			name: "other count records are ignored",
			inputs: []string{
				"SF:a.rs\nFNDA:18446744073709551615,f\nBRDA:461,0,0,-\n" +
					"BRDA:461,0,1,18446744073709551615\nDA:461,18446744073709551615\nend_of_record\n",
			},
			want: full,
		},
		{
			name:    "count beyond unsigned 64 bits is an error",
			inputs:  []string{"SF:a.rs\nDA:1,18446744073709551616\nend_of_record\n"},
			wantErr: "invalid DA values",
		},
		{
			name:    "negative count is an error",
			inputs:  []string{"SF:a.rs\nDA:1,-1\nend_of_record\n"},
			wantErr: "invalid DA values",
		},
		{
			name:    "space after plus sign in DA line number is an error",
			inputs:  []string{"SF:a.rs\nDA:+ 5,1\nend_of_record\n"},
			wantErr: "invalid DA values",
		},
		{
			name:    "space after minus sign in DA line number is an error",
			inputs:  []string{"SF:a.rs\nDA:- 0,1\nend_of_record\n"},
			wantErr: "invalid DA values",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			paths := make([]string, 0, len(tt.inputs))
			for i, in := range tt.inputs {
				paths = append(paths, writeFile(t, dir, string(rune('a'+i))+".info", in))
			}
			out := filepath.Join(dir, "out", "merged.info")

			rt, _, _ := makeRT("", "")
			err := (&coverage.MergeCmd{Profiles: paths, Output: out, Format: "lcov"}).Run(rt)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)

			data, err := os.ReadFile(out)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(data))
		})
	}
}

func TestLCOVReportSaturatedCounts(t *testing.T) {
	t.Parallel()

	const covered = "SF:a.rs\nDA:1,18446744073709551615\nLF:1\nLH:1\nend_of_record\n"

	tests := []struct {
		name       string
		input      string
		wantMerged string
		wantErr    string
	}{
		{
			name:       "saturated count is covered",
			input:      "SF:a.rs\nDA:1,18446744073709551615\nend_of_record\n",
			wantMerged: covered,
		},
		{
			name: "paths that normalize to one file stop at the maximum",
			input: "SF:a.rs\nDA:1,18446744073709551615\nend_of_record\n" +
				"SF:./a.rs\nDA:1,1\nend_of_record\n",
			wantMerged: covered,
		},
		{
			name:       "uncovered line beside a saturated one fails the minimum",
			input:      "SF:a.rs\nDA:1,18446744073709551615\nDA:2,0\nend_of_record\n",
			wantMerged: "SF:a.rs\nDA:1,18446744073709551615\nDA:2,0\nLF:2\nLH:1\nend_of_record\n",
			wantErr:    "below minimum",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			in := writeFile(t, dir, "in.info", tt.input)
			merged := filepath.Join(dir, "merged.info")
			minLine := 100.0

			rt, stdout, _ := makeRT("", "")
			err := (&coverage.ReportCmd{
				Profiles: []string{in},
				Format:   "lcov",
				Merged:   merged,
				MinLine:  &minLine,
			}).Run(rt)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
				assert.Contains(t, stdout.String(), "100.0")
			}

			data, err := os.ReadFile(merged)
			require.NoError(t, err)
			assert.Equal(t, tt.wantMerged, string(data))
		})
	}
}
