package runtime_test

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestRuntime(t *testing.T) {
	t.Parallel()

	env := map[string]string{
		"GITHUB_OUTPUT":       "/out",
		"GITHUB_ENV":          "/env",
		"GITHUB_STEP_SUMMARY": "/sum",
	}
	rt := &runtime.Runtime{
		LookupEnv: func(k string) (string, bool) {
			v, ok := env[k]
			return v, ok
		},
	}

	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "output path", got: rt.OutputPath(), want: "/out"},
		{name: "env path", got: rt.EnvPath(), want: "/env"},
		{name: "summary path", got: rt.SummaryPath(), want: "/sum"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.got)
		})
	}
}

func TestExitError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		err         error
		wantCode    int
		wantPrinted bool
		wantMsg     string
		wantUnwrap  string
	}{
		{name: "nil error", err: nil, wantCode: runtime.ExitOK},
		{name: "plain error", err: errors.New("boom"), wantCode: runtime.ExitFailure, wantMsg: "boom"},
		{
			name:        "printed exit error",
			err:         &runtime.ExitError{Code: 7, Err: errors.New("seven"), Printed: true},
			wantCode:    7,
			wantPrinted: true,
			wantMsg:     "seven",
			wantUnwrap:  "seven",
		},
		{
			name:     "exit error with nil inner error",
			err:      &runtime.ExitError{Code: runtime.ExitUsage},
			wantCode: runtime.ExitUsage,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.wantCode, runtime.ExitCodeOf(tc.err))
			assert.Equal(t, tc.wantPrinted, runtime.IsPrinted(tc.err))
			if tc.err != nil {
				assert.Equal(t, tc.wantMsg, tc.err.Error())
			}
			var ee *runtime.ExitError
			if errors.As(tc.err, &ee) && tc.wantUnwrap != "" {
				assert.EqualError(t, ee.Unwrap(), tc.wantUnwrap)
			}
		})
	}
}
