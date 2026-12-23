package release_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestParseRelease(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		input  string
		want   string
		wantOK bool
	}{
		{name: "stable semver", input: "v1.2.3", want: "v1.2.3", wantOK: true},
		{name: "prerelease semver", input: "v1.2.3-rc.4", want: "v1.2.3-rc.4", wantOK: true},
		{name: "leading zero rejected", input: "v01.2.3", wantOK: false},
		{name: "junk rejected", input: "v2-junk", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sv, ok := release.ParseRelease(tc.input)
			assert.Equal(t, tc.wantOK, ok)
			if tc.wantOK {
				assert.Equal(t, tc.want, sv.String())
			}
		})
	}
}

func TestParseStable(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		input  string
		want   string
		wantOK bool
	}{
		{name: "stable semver", input: "v1.2.3", want: "v1.2.3", wantOK: true},
		{name: "prerelease rejected", input: "v1.2.3-rc.1", wantOK: false},
		{name: "invalid rejected", input: "nope", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sv, ok := release.ParseStable(tc.input)
			assert.Equal(t, tc.wantOK, ok)
			if tc.wantOK {
				assert.Equal(t, tc.want, sv.String())
			}
		})
	}
}

func TestCompare(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		a    string
		b    string
		sign int
	}{
		{name: "prerelease less than stable", a: "v1.2.3-rc.4", b: "v1.2.3", sign: -1},
		{name: "numeric minor ordering", a: "v0.9.0", b: "v0.10.0", sign: -1},
		{name: "equal versions", a: "v1.0.0", b: "v1.0.0", sign: 0},
		{name: "greater major", a: "v2.0.0", b: "v1.9.9", sign: 1},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			a, ok := release.ParseRelease(tc.a)
			require.True(t, ok)
			b, ok := release.ParseRelease(tc.b)
			require.True(t, ok)
			cmp := release.Compare(a, b)
			switch tc.sign {
			case -1:
				assert.Less(t, cmp, 0)
			case 0:
				assert.Equal(t, 0, cmp)
			case 1:
				assert.Greater(t, cmp, 0)
			}
		})
	}
}

func TestBump(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		base    string
		part    string
		want    string
		wantErr bool
	}{
		{name: "patch bump", base: "v1.2.3", part: "patch", want: "v1.2.4"},
		{name: "minor bump", base: "v1.2.3", part: "minor", want: "v1.3.0"},
		{name: "major bump", base: "v1.2.3", part: "major", want: "v2.0.0"},
		{name: "invalid bump part", base: "v1.2.3", part: "invalid", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			sv, ok := release.ParseStable(tc.base)
			require.True(t, ok)
			got, err := sv.Bump(tc.part)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got.String())
		})
	}
}
