package golang_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/golang"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestPGOUnreadableProfile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		run     func(dir, file string, rt *runtime.Runtime) error
		wantErr string
	}{
		{
			name: "no candidate",
			run: func(dir, file string, rt *runtime.Runtime) error {
				return (&golang.ChangedCmd{Candidate: filepath.Join(dir, "none"), Committed: file}).Run(rt)
			},
			wantErr: "read candidate profile",
		},
		{
			name: "committed is a directory",
			run: func(dir, file string, rt *runtime.Runtime) error {
				return (&golang.ChangedCmd{Candidate: file, Committed: dir}).Run(rt)
			},
			wantErr: "read committed profile",
		},
		{
			name: "validate a missing file",
			run: func(dir, _ string, rt *runtime.Runtime) error {
				return (&golang.ValidateCmd{Profile: filepath.Join(dir, "none")}).Run(rt)
			},
			wantErr: "stat profile",
		},
		{
			name: "validate a directory",
			run: func(dir, _ string, rt *runtime.Runtime) error {
				return (&golang.ValidateCmd{Profile: dir}).Run(rt)
			},
			wantErr: "empty or a directory",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			file := filepath.Join(dir, "file")
			require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
			rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}
			require.ErrorContains(t, tc.run(dir, file, rt), tc.wantErr)
		})
	}
}
