package shard_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/shard"
)

func TestGroupsListCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		useConfig     bool
		groupName     string
		wantErr       bool
		wantStdout    string
		wantStdoutAll []string
	}{
		{name: "unit-cmd group", groupName: "unit-cmd", wantStdout: "example.com/demo/cmd/app\n"},
		{name: "integration group", groupName: "integration", wantStdout: "example.com/demo/pkg/c\n"},
		{name: "e2e group", groupName: "e2e", wantStdout: "example.com/demo/pkg/d\n"},
		{name: "yaml config all group", useConfig: true, groupName: "all", wantStdoutAll: []string{"example.com/demo/cmd/app"}},
		{name: "yaml config rest group", useConfig: true, groupName: "rest", wantStdoutAll: []string{"example.com/demo/pkg/a"}},
		{name: "unknown group fails", useConfig: true, groupName: "nope", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := setupModule(t)
			var opts shard.GroupOptions
			if tc.useConfig {
				cfgPath := writeFile(t, dir, "groups.yml",
					"groups:\n  unit-cmd:\n    - cmd\nrest_group: rest\nall_group: all\nbuild_tag: docker\ne2e_pattern: E2E\nallow_empty_tag_groups: true\n",
				)
				opts = shard.GroupOptions{Config: cfgPath, Dir: dir}
			} else {
				opts = shard.GroupOptions{
					Group:      map[string]string{"unit-cmd": "cmd"},
					RestGroup:  "unit-rest",
					AllGroup:   "unit-all",
					BuildTag:   "docker",
					E2EPattern: "E2E",
					Dir:        dir,
				}
			}

			rt, stdout, _ := makeRT("")
			err := (&shard.GroupsListCmd{GroupOptions: opts, Name: tc.groupName}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.wantStdout != "" {
				assert.Equal(t, tc.wantStdout, stdout.String())
			}
			for _, want := range tc.wantStdoutAll {
				assert.Contains(t, stdout.String(), want)
			}
		})
	}
}

func TestGroupsCheckCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		setup      func(t *testing.T) shard.GroupOptions
		wantErr    bool
		wantStdout string
		wantStderr string
	}{
		{
			name: "valid partition passes",
			setup: func(t *testing.T) shard.GroupOptions {
				t.Helper()
				return shard.GroupOptions{
					Group:      map[string]string{"unit-cmd": "cmd"},
					RestGroup:  "unit-rest",
					AllGroup:   "unit-all",
					BuildTag:   "docker",
					E2EPattern: "E2E",
					Dir:        setupModule(t),
				}
			},
			wantStdout: "OK: 5 packages, shards partition them; integration=1 e2e=1",
		},
		{
			name: "yaml config allowing empty tag groups passes",
			setup: func(t *testing.T) shard.GroupOptions {
				t.Helper()
				dir := setupModule(t)
				cfgPath := writeFile(t, dir, "groups.yml",
					"groups:\n  unit-cmd:\n    - cmd\nrest_group: rest\nall_group: all\nbuild_tag: docker\ne2e_pattern: E2E\nallow_empty_tag_groups: true\n",
				)
				return shard.GroupOptions{Config: cfgPath, Dir: dir}
			},
			wantStdout: "OK:",
		},
		{
			name: "overlapping groups fails",
			setup: func(t *testing.T) shard.GroupOptions {
				t.Helper()
				return shard.GroupOptions{
					Group:      map[string]string{"g1": "cmd", "g2": "cmd/app"},
					RestGroup:  "unit-rest",
					AllGroup:   "unit-all",
					BuildTag:   "docker",
					E2EPattern: "E2E",
					Dir:        setupModule(t),
				}
			},
			wantErr:    true,
			wantStderr: "assign",
		},
		{
			name: "empty integration and e2e groups fail when disallowed",
			setup: func(t *testing.T) shard.GroupOptions {
				t.Helper()
				return shard.GroupOptions{
					Group:      map[string]string{"unit-cmd": "cmd"},
					RestGroup:  "unit-rest",
					AllGroup:   "unit-all",
					BuildTag:   "nonexistent",
					E2EPattern: "NO_MATCH",
					Dir:        setupModule(t),
				}
			},
			wantErr:    true,
			wantStderr: "selects no package",
		},
		{
			name: "untagged E2E test fails check",
			setup: func(t *testing.T) shard.GroupOptions {
				t.Helper()
				dir := setupModule(t)
				writeFile(t, dir, "pkg/untagged/u.go", "package untagged\n")
				writeFile(t, dir, "pkg/untagged/u_test.go", "package untagged\nimport \"testing\"\nfunc TestLeakE2E(t *testing.T) {}\n")
				return shard.GroupOptions{
					Group:      map[string]string{"unit-cmd": "cmd"},
					RestGroup:  "unit-rest",
					AllGroup:   "unit-all",
					BuildTag:   "docker",
					E2EPattern: "E2E",
					Dir:        dir,
				}
			},
			wantErr:    true,
			wantStderr: "not selected by the e2e group",
		},
		{
			name: "invalid yaml config fails",
			setup: func(t *testing.T) shard.GroupOptions {
				t.Helper()
				dir := setupModule(t)
				badCfg := writeFile(t, dir, "bad.yml", "groups: [bad\n")
				return shard.GroupOptions{Config: badCfg, Dir: dir}
			},
			wantErr: true,
		},
		{
			name: "missing config file fails",
			setup: func(t *testing.T) shard.GroupOptions {
				t.Helper()
				dir := setupModule(t)
				return shard.GroupOptions{Config: filepath.Join(dir, "nope.yml"), Dir: dir}
			},
			wantErr: true,
		},
		{
			name: "invalid e2e regex fails",
			setup: func(t *testing.T) shard.GroupOptions {
				t.Helper()
				return shard.GroupOptions{E2EPattern: "[bad", Dir: setupModule(t)}
			},
			wantErr: true,
		},
		{
			name: "non-module directory fails",
			setup: func(t *testing.T) shard.GroupOptions {
				t.Helper()
				return shard.GroupOptions{Dir: t.TempDir()}
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opts := tc.setup(t)
			rt, stdout, stderr := makeRT("")
			err := (&shard.GroupsCheckCmd{GroupOptions: opts}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				if tc.wantStderr != "" {
					assert.Contains(t, stderr.String(), tc.wantStderr)
				}
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.wantStdout)
		})
	}
}
