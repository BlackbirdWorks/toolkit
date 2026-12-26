package release_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestPlanRefusals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		change  func(*release.PlanCmd)
		wantErr string
	}{
		{name: "unknown scheme", change: func(c *release.PlanCmd) { c.Scheme = "x" }, wantErr: "unknown --scheme"},
		{
			name:    "no repository",
			change:  func(c *release.PlanCmd) { c.SHA = ""; c.Dir += "/none" },
			wantErr: "HEAD commit",
		},
		{name: "push without a name", change: func(c *release.PlanCmd) {
			c.EventName, c.AllowPush, c.RefName = "push", true, ""
		}, wantErr: "requires --ref-name"},
		{name: "push of a branch", change: func(c *release.PlanCmd) {
			c.EventName, c.AllowPush, c.RefName = "push", true, "main"
		}, wantErr: "not a release version"},
		{
			name:    "dry run is not a boolean",
			change:  func(c *release.PlanCmd) { c.DryRun = "yes" },
			wantErr: "true or false",
		},
		{name: "unknown bump", change: func(c *release.PlanCmd) { c.Bump = "huge" }, wantErr: "unknown bump"},
		{name: "not main", change: func(c *release.PlanCmd) { c.Ref = "refs/heads/x" }, wantErr: "main only"},
		{name: "bad initial version", change: func(c *release.PlanCmd) {
			c.InitialVersion = "one"
		}, wantErr: "invalid --initial-version"},
		{name: "major two", change: func(c *release.PlanCmd) { c.InitialVersion = "v2.0.0" }, wantErr: "major >= 2"},
		{name: "release tag on a dry run", change: func(c *release.PlanCmd) {
			c.ReleaseTag, c.DryRun = "v1.0.0", "true"
		}, wantErr: "set dry_run=false"},
		{name: "release tag is no version", change: func(c *release.PlanCmd) {
			c.ReleaseTag = "x"
		}, wantErr: "not a release version"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := &release.PlanCmd{
				EventName: "workflow_dispatch", Ref: "refs/heads/main", SHA: "abc", DryRun: "false",
				AllowedBumps: []string{"patch", "minor", "major"}, InitialVersion: "v0.1.0", Dir: initRepo(t),
			}
			tc.change(cmd)
			rt, _, _ := makeRT("", "", "")
			require.ErrorContains(t, cmd.Run(rt), tc.wantErr)
		})
	}
}

func TestPlanVersionFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string // "" leaves the file out
		dry     string
		wantErr string
	}{
		{name: "matches", content: "v0.1.0\n"},
		{name: "matches on a dry run", content: "v0.1.0", dry: "true"},
		{name: "names the previous release", content: "v0.0.9\n", wantErr: "set VERSION to v0.1.0"},
		{name: "mismatch on a dry run", content: "v0.0.9\n", dry: "true", wantErr: "VERSION holds v0.0.9"},
		{name: "empty", content: " \n", wantErr: "VERSION holds nothing"},
		{name: "missing", wantErr: "read VERSION"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := initRepo(t)
			if tc.content != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "VERSION"), []byte(tc.content), 0o600))
			}
			dry := "false"
			if tc.dry != "" {
				dry = tc.dry
			}
			cmd := &release.PlanCmd{
				EventName: "workflow_dispatch", Ref: "refs/heads/main", SHA: "abc", DryRun: dry,
				AllowedBumps: []string{"patch", "minor", "major"}, InitialVersion: "v0.1.0", Dir: dir,
				VersionFile: "VERSION",
			}
			rt, _, _ := makeRT("", "", "")
			err := cmd.Run(rt)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}
