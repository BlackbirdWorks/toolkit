package cache_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cache"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestTrimIfLow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		minFreeGB int
		maxGB     int
		want      []string
		kept      bool
	}{
		{name: "enough room", maxGB: 1, kept: true},
		{name: "too large", maxGB: -1, want: []string{"is over -1GB", "1 files"}},
		{
			name: "too little free", minFreeGB: 1 << 30,
			want: []string{"GB free", "1 files", "still below"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.minFreeGB > 0 && goruntime.GOOS == "windows" {
				t.Skip("freeDiskBytes is not implemented on Windows")
			}
			dir := t.TempDir()
			entry := filepath.Join(dir, "entry")
			require.NoError(t, os.WriteFile(entry, []byte("x"), 0o644))
			var out bytes.Buffer
			// a negative age puts the cutoff in the future, so that the new entry is old enough
			require.NoError(t, (&cache.TrimCmd{
				Dir: dir, IfLow: true, Minutes: -1, AgedMinutes: -1, MinFreeGB: tc.minFreeGB, MaxGB: tc.maxGB,
			}).Run(&runtime.Runtime{Ctx: context.Background(), Stdout: &out, Stderr: &out}))
			for _, want := range tc.want {
				assert.Contains(t, out.String(), want)
			}
			if tc.kept {
				assert.FileExists(t, entry)
			} else {
				assert.NoFileExists(t, entry)
			}
		})
	}
}
