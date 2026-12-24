package release_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestPlanCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setup      func(t *testing.T) (release.PlanCmd, string, string)
		wantErr    bool
		wantStdout string
		wantKV     map[string]string
		wantSumSub string
	}{
		{
			name: "highest stable tag wins numerically",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := initRepo(t, "v0.9.0", "v0.10.0", "v0.11.0-rc.1", "v2-junk")
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "minor",
					DryRun:         "false",
					AllowedBumps:   []string{"minor", "major"},
					InitialVersion: "v0.1.0",
					AllowPush:      true,
					Dir:            dir,
				}, filepath.Join(dir, "out"), ""
			},
			wantKV: map[string]string{"tag": "v0.11.0", "create-tag": "true", "dry-run": "false"},
		},
		{
			name: "disallowed bump refused",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "patch",
					DryRun:         "false",
					AllowedBumps:   []string{"minor", "major"},
					InitialVersion: "v0.1.0",
					Dir:            initRepo(t, "v0.10.0"),
				}, "", ""
			},
			wantErr:    true,
			wantStdout: "not offered",
		},
		{
			name: "major >= 2 refused when disallowed",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "major",
					DryRun:         "false",
					AllowedBumps:   []string{"patch", "minor", "major"},
					InitialVersion: "v0.1.0",
					Dir:            initRepo(t, "v1.2.3"),
				}, "", ""
			},
			wantErr:    true,
			wantStdout: "major >= 2",
		},
		{
			name: "pre-release floor check refuses lower initial version",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{
					EventName:            "workflow_dispatch",
					Ref:                  "refs/heads/main",
					Bump:                 "minor",
					DryRun:               "true",
					AllowedBumps:         []string{"patch", "minor", "major"},
					InitialVersion:       "v0.1.0",
					CheckPrereleaseFloor: true,
					Dir:                  initRepo(t, "v1.0.0-rc.1"),
				}, "", ""
			},
			wantErr:    true,
			wantStdout: "pre-release",
		},
		{
			name: "resumes existing tag on HEAD",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := initRepo(t, "v1.2.3")
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "major",
					DryRun:         "false",
					AllowedBumps:   []string{"patch", "minor", "major"},
					InitialVersion: "v0.1.0",
					AllowMajorV2:   true,
					ResumeExisting: true,
					Dir:            dir,
				}, filepath.Join(dir, "out"), ""
			},
			wantKV: map[string]string{"tag": "v1.2.3", "resume": "true", "create-tag": "false"},
		},
		{
			name: "push event allowed with prerelease",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := initRepo(t, "v0.1.0")
				return release.PlanCmd{
					EventName:       "push",
					Ref:             "refs/tags/v0.2.0-rc.1",
					RefName:         "v0.2.0-rc.1",
					AllowPush:       true,
					AllowPrerelease: true,
					Dir:             dir,
				}, filepath.Join(dir, "out"), ""
			},
		},
		{
			name: "release-tag republish succeeds",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := initRepo(t, "v0.1.0")
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/tags/v0.1.0",
					ReleaseTag:     "v0.1.0",
					DryRun:         "false",
					AllowedBumps:   []string{"minor", "major"},
					InitialVersion: "v0.1.0",
					Dir:            dir,
				}, filepath.Join(dir, "out"), ""
			},
		},
		{
			name: "first release writes module summary",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := initRepo(t)
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "minor",
					DryRun:         "true",
					AllowedBumps:   []string{"minor"},
					InitialVersion: "v0.1.0",
					ModulePath:     "github.com/blackbirdworks/toolkit",
					Dir:            dir,
				}, filepath.Join(dir, "out"), filepath.Join(dir, "sum.md")
			},
			wantSumSub: "go get github.com/blackbirdworks/toolkit@v0.1.0",
		},
		{
			name: "require-on-main passes when HEAD matches origin/main",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := t.TempDir()
				origin := filepath.Join(dir, "origin.git")
				src := filepath.Join(dir, "src")
				clone := filepath.Join(dir, "clone")
				require.NoError(t, os.MkdirAll(src, 0o755))
				runGit(t, src, "init", "-q", "-b", "main")
				runGit(t, src, "commit", "-q", "--allow-empty", "-m", "one")
				runGit(t, dir, "clone", "-q", "--bare", src, origin)
				runGit(t, dir, "clone", "-q", origin, clone)
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					DryRun:         "false",
					AllowedBumps:   []string{"patch", "minor", "major"},
					InitialVersion: "v0.1.0",
					RequireOnMain:  true,
					MainRef:        "refs/remotes/origin/main",
					Dir:            clone,
				}, filepath.Join(dir, "out"), ""
			},
		},
		{
			name: "require-on-main fails when HEAD is ahead of origin/main",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := t.TempDir()
				origin := filepath.Join(dir, "origin.git")
				src := filepath.Join(dir, "src")
				clone := filepath.Join(dir, "clone")
				require.NoError(t, os.MkdirAll(src, 0o755))
				runGit(t, src, "init", "-q", "-b", "main")
				runGit(t, src, "commit", "-q", "--allow-empty", "-m", "one")
				runGit(t, dir, "clone", "-q", "--bare", src, origin)
				runGit(t, dir, "clone", "-q", origin, clone)
				runGit(t, clone, "commit", "-q", "--allow-empty", "-m", "ahead")
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "patch",
					DryRun:         "false",
					AllowedBumps:   []string{"patch"},
					InitialVersion: "v0.1.0",
					RequireOnMain:  true,
					MainRef:        "refs/remotes/origin/main",
					Dir:            clone,
				}, "", ""
			},
			wantErr: true,
		},
		{
			name: "require-on-main fails when main ref missing",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "patch",
					DryRun:         "false",
					AllowedBumps:   []string{"patch"},
					InitialVersion: "v0.1.0",
					RequireOnMain:  true,
					MainRef:        "refs/remotes/origin/missing",
					Dir:            initRepo(t),
				}, "", ""
			},
			wantErr: true,
		},
		{
			name: "invalid dry_run fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "workflow_dispatch", DryRun: "maybe", AllowedBumps: []string{"minor"}, InitialVersion: "v0.1.0", Dir: initRepo(t)}, "", ""
			},
			wantErr: true,
		},
		{
			name: "push event disallowed fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "push", RefName: "v0.1.0", AllowPush: false, Dir: initRepo(t)}, "", ""
			},
			wantErr: true,
		},
		{
			name: "non-main branch release fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "workflow_dispatch", Ref: "refs/heads/feat", Bump: "minor", DryRun: "false", AllowedBumps: []string{"minor"}, InitialVersion: "v0.1.0", Dir: initRepo(t)}, "", ""
			},
			wantErr: true,
		},
		{
			name: "missing release tag fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "workflow_dispatch", Ref: "refs/tags/v9.9.9", ReleaseTag: "v9.9.9", DryRun: "false", AllowedBumps: []string{"minor"}, InitialVersion: "v0.1.0", Dir: initRepo(t, "v0.1.0")}, "", ""
			},
			wantErr: true,
		},
		{
			name: "dry-run with release-tag fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "workflow_dispatch", Ref: "refs/tags/v0.1.0", ReleaseTag: "v0.1.0", DryRun: "true", AllowedBumps: []string{"minor"}, InitialVersion: "v0.1.0", Dir: initRepo(t, "v0.1.0")}, "", ""
			},
			wantErr: true,
		},
		{
			name: "unknown event fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "unknown", Dir: initRepo(t)}, "", ""
			},
			wantErr: true,
		},
		{
			name: "invalid initial version fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "workflow_dispatch", DryRun: "true", AllowedBumps: []string{"minor"}, InitialVersion: "bad", Dir: initRepo(t)}, "", ""
			},
			wantErr: true,
		},
		{
			name: "invalid release-tag format fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "workflow_dispatch", Ref: "refs/tags/bad", ReleaseTag: "bad", DryRun: "false", Dir: initRepo(t)}, "", ""
			},
			wantErr: true,
		},
		{
			name: "push bad tag version fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "push", RefName: "bad", AllowPush: true, Dir: initRepo(t)}, "", ""
			},
			wantErr: true,
		},
		{
			name: "push empty ref name fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "push", RefName: "", AllowPush: true, Dir: initRepo(t)}, "", ""
			},
			wantErr: true,
		},
		{
			name: "release-tag on branch ref fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "workflow_dispatch", Ref: "refs/heads/main", ReleaseTag: "v0.1.0", DryRun: "false", Dir: initRepo(t, "v0.1.0")}, "", ""
			},
			wantErr: true,
		},
		{
			name: "default bump selects first allowed when minor omitted",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := initRepo(t, "v0.1.0")
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					DryRun:         "true",
					AllowedBumps:   []string{"patch"},
					InitialVersion: "v0.1.0",
					Dir:            dir,
				}, filepath.Join(dir, "out"), ""
			},
			wantKV: map[string]string{"tag": "v0.1.1"},
		},
		{
			name: "non-git directory fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{EventName: "workflow_dispatch", Dir: t.TempDir()}, "", ""
			},
			wantErr: true,
		},
		{
			name: "fixed-major scheme uses min-tag when only reserved tags exist",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := initRepo(t, "v1.0.1", "v1.0.18", "v2.0.0")
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "minor",
					DryRun:         "true",
					AllowedBumps:   []string{"minor", "major"},
					InitialVersion: "v0.1.0",
					Scheme:         "fixed-major",
					FixedMajor:     1,
					MinTag:         "v1.1.0",
					ReserveRanges:  []string{"v1.0.x"},
					Dir:            dir,
				}, filepath.Join(dir, "out"), ""
			},
			wantKV: map[string]string{"tag": "v1.1.0", "latest": ""},
		},
		{
			name: "fixed-major scheme maps major bump to middle segment",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := initRepo(t, "v1.0.18", "v1.2.4")
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "major",
					DryRun:         "true",
					AllowedBumps:   []string{"minor", "major"},
					InitialVersion: "v0.1.0",
					Scheme:         "fixed-major",
					FixedMajor:     1,
					MinTag:         "v1.1.0",
					ReserveRanges:  []string{"v1.0.0-v1.0.18"},
					Dir:            dir,
				}, filepath.Join(dir, "out"), ""
			},
			wantKV: map[string]string{"tag": "v1.3.0", "latest": "v1.2.4"},
		},
		{
			name: "fixed-major scheme maps minor bump to last segment",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				dir := initRepo(t, "v1.2.4")
				return release.PlanCmd{
					EventName:      "workflow_dispatch",
					Ref:            "refs/heads/main",
					Bump:           "minor",
					DryRun:         "true",
					AllowedBumps:   []string{"minor", "major"},
					InitialVersion: "v0.1.0",
					Scheme:         "fixed-major",
					FixedMajor:     1,
					MinTag:         "v1.1.0",
					ReserveRanges:  []string{"v1.0.*"},
					Dir:            dir,
				}, filepath.Join(dir, "out"), ""
			},
			wantKV: map[string]string{"tag": "v1.2.5"},
		},
		{
			name: "release-tag inside reserved range is refused",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{
					EventName:     "workflow_dispatch",
					Ref:           "refs/tags/v1.0.5",
					ReleaseTag:    "v1.0.5",
					DryRun:        "false",
					Scheme:        "fixed-major",
					FixedMajor:    1,
					MinTag:        "v1.1.0",
					ReserveRanges: []string{"v1.0.x"},
					Dir:           initRepo(t, "v1.0.5"),
				}, "", ""
			},
			wantErr:    true,
			wantStdout: "below --min-tag",
		},
		{
			name: "push tag in reserved range refused",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{
					EventName:     "push",
					RefName:       "v1.0.5",
					AllowPush:     true,
					ReserveRanges: []string{"v1.0.5"},
					Dir:           initRepo(t, "v1.0.5"),
				}, "", ""
			},
			wantErr:    true,
			wantStdout: "reserved range",
		},
		{
			name: "invalid bump-map fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{
					EventName: "workflow_dispatch",
					BumpMap:   []string{"bad"},
					Dir:       initRepo(t),
				}, "", ""
			},
			wantErr: true,
		},
		{
			name: "invalid min-tag fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{
					EventName: "workflow_dispatch",
					MinTag:    "not-semver",
					Dir:       initRepo(t),
				}, "", ""
			},
			wantErr: true,
		},
		{
			name: "invalid reserve-range fails",
			setup: func(t *testing.T) (release.PlanCmd, string, string) {
				t.Helper()
				return release.PlanCmd{
					EventName:     "workflow_dispatch",
					ReserveRanges: []string{"v1.2.3.4"},
					Dir:           initRepo(t),
				}, "", ""
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cmd, outPath, sumPath := tc.setup(t)
			rt, stdout, _ := makeRT("", outPath, sumPath)
			err := cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				if tc.wantStdout != "" {
					assert.Contains(t, stdout.String(), tc.wantStdout)
				}
				return
			}
			require.NoError(t, err)
			if tc.wantKV != nil {
				kv := parseKV(t, outPath)
				for k, v := range tc.wantKV {
					assert.Equal(t, v, kv[k], k)
				}
			}
			if tc.wantSumSub != "" {
				sumData, readErr := os.ReadFile(sumPath)
				require.NoError(t, readErr)
				assert.Contains(t, string(sumData), tc.wantSumSub)
			}
		})
	}
}
