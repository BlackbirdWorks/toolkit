package release_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestOutcomeCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cmd     release.OutcomeCmd
		wantErr bool
	}{
		{name: "publish succeeded", cmd: release.OutcomeCmd{DryRun: "false", Plan: "success", Publish: "success"}},
		{name: "dry-run succeeded", cmd: release.OutcomeCmd{DryRun: "true", Plan: "success", DryJob: "success"}},
		{name: "build failure already failed run", cmd: release.OutcomeCmd{DryRun: "false", Plan: "success", Build: "failure"}},
		{name: "verify cancelled already failed run", cmd: release.OutcomeCmd{DryRun: "false", Plan: "success", Verify: "cancelled"}},
		{name: "publish skipped without failure fails", cmd: release.OutcomeCmd{DryRun: "false", Plan: "success", Publish: "skipped"}, wantErr: true},
		{name: "dry-run skipped without failure fails", cmd: release.OutcomeCmd{DryRun: "true", Plan: "success", DryJob: "skipped"}, wantErr: true},
		{name: "invalid dry-run fails", cmd: release.OutcomeCmd{DryRun: "weird", Plan: "success"}, wantErr: true},
		{name: "skipped plan fails", cmd: release.OutcomeCmd{DryRun: "true", Plan: "skipped"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rt, _, _ := makeRT("", "", "")
			err := tc.cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
