package rust_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/rust"
)

func TestAuditableArgv(t *testing.T) {
	t.Parallel()

	const triple = "--target=x86_64-unknown-linux-gnu.2.36"
	tests := []struct {
		name    string
		cargo   string
		args    []string
		want    []string
		wantErr string
	}{
		{
			name: "release tool form",
			args: []string{"zigbuild", triple, "--release", "--locked", "-p=semaffore"},
			want: []string{"cargo", "auditable", "zigbuild", triple, "--release", "--locked", "-p=semaffore"},
		},
		{
			name: "target in two arguments",
			args: []string{"build", "--target", "aarch64-unknown-linux-gnu", "-p", "name"},
			want: []string{"cargo", "auditable", "build", "--target", "aarch64-unknown-linux-gnu", "-p", "name"},
		},
		{
			name: "no target",
			args: []string{"build", "--release"},
			want: []string{"cargo", "auditable", "build", "--release"},
		},
		{
			name: "subcommand alone",
			args: []string{"build"},
			want: []string{"cargo", "auditable", "build"},
		},
		{
			name: "passthrough, features and manifest path",
			args: []string{
				"rustc", triple, "--features", "x", "--manifest-path", "a b/Cargo.toml", "--", "--target=y", "",
			},
			want: []string{
				"cargo", "auditable", "rustc", triple, "--features", "x", "--manifest-path", "a b/Cargo.toml",
				"--", "--target=y", "",
			},
		},
		{
			name: "looks like a target",
			args: []string{"build", "--features", "--target-foo", "--target="},
			want: []string{"cargo", "auditable", "build", "--features", "--target-foo", "--target="},
		},
		{
			name:  "cargo from the environment",
			cargo: "/opt/rust/bin/cargo",
			args:  []string{"build"},
			want:  []string{"/opt/rust/bin/cargo", "auditable", "build"},
		},
		{name: "no arguments", wantErr: "no cargo subcommand"},
		{name: "empty subcommand", args: []string{""}, wantErr: `got ""`},
		{name: "flag first", args: []string{triple, "zigbuild"}, wantErr: "got \"--target="},
		{name: "toolchain first", args: []string{"+nightly", "build"}, wantErr: `got "+nightly"`},
		{name: "separator first", args: []string{"--", "build"}, wantErr: `got "--"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := rust.AuditableArgv(tt.cargo, tt.args)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.Nil(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}
