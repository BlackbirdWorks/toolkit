package cli_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/cli"
)

func TestMainToolPath(t *testing.T) {
	t.Parallel()
	const tool = "/nonexistent/hidden-value"
	const ref = "example.com/a@sha256:1"

	tests := []struct {
		name string
		args []string
	}{
		{name: "platform-digest", args: []string{"docker", "platform-digest", "--docker", tool, ref, "linux/amd64"}},
		{name: "verify-image", args: []string{"docker", "verify-image", "--docker", tool, ref, "1.0.0"}},
		{name: "sbom", args: []string{"check", "sbom", "--docker", tool, "--image", ref, "--require", "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			env := func(string) (string, bool) { return "", false }

			code := cli.Main(context.Background(), tt.args, nil, &stdout, &stderr, env, cli.BuildInfo{})

			require.NotZero(t, code)
			got := stdout.String() + stderr.String()
			assert.Contains(t, got, "no such file")
			assert.NotContains(t, got, "hidden-value")
		})
	}
}
