package release_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestExtractImages(t *testing.T) {
	t.Parallel()

	d1 := "sha256:" + strings.Repeat("a", 64)
	d2 := "sha256:" + strings.Repeat("b", 64)
	repo := "ghcr.io/blackbirdworks/semaffore"

	tests := []struct {
		name     string
		input    string
		wantLen  int
		wantName string
		wantErr  bool
	}{
		{
			name: "deduplicates images by digest",
			input: `[{"type":"Docker Image","name":"` + repo + `:staging-1","extra":{"Digest":"` + d1 + `"}},` +
				`{"type":"Docker Image","name":"` + repo + `:v1.0.0","extra":{"Digest":"` + d1 + `"}},` +
				`{"type":"Docker Image","name":"` + repo + `:v1.0.1","extra":{"Digest":"` + d2 + `"}}]`,
			wantLen:  2,
			wantName: repo,
		},
		{
			name:     "preserves registry port when no tag",
			input:    `[{"type":"Docker Image","name":"localhost:5000/app","extra":{"Digest":"` + d1 + `"}}]`,
			wantLen:  1,
			wantName: "localhost:5000/app",
		},
		{
			name:    "rejects missing docker images",
			input:   `[{"type":"Archive","name":"a.tar.gz"}]`,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			imgs, err := release.ExtractImages([]byte(tc.input))
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Len(t, imgs, tc.wantLen)
			assert.Equal(t, tc.wantName, imgs[0].Name)
		})
	}
}

func TestImagesCmd(t *testing.T) {
	t.Parallel()

	d1 := "sha256:" + strings.Repeat("d", 64)

	tests := []struct {
		name       string
		content    string
		missing    bool
		wantErr    bool
		wantStdout string
	}{
		{
			name:       "emits image digests from artifacts json",
			content:    `[{"type":"Docker Image","name":"ghcr.io/o/app:v1.0.0","extra":{"Digest":"` + d1 + `"}}]`,
			wantStdout: d1,
		},
		{
			name:    "rejects invalid digest",
			content: `[{"type":"Docker Image","name":"o/a:v1","extra":{"Digest":"bad"}}]`,
			wantErr: true,
		},
		{
			name:    "missing artifacts file returns error",
			missing: true,
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			artFile := filepath.Join(dir, "artifacts.json")
			if !tc.missing {
				require.NoError(t, os.WriteFile(artFile, []byte(tc.content), 0o600))
			}

			rt, stdout, _ := makeRT("", filepath.Join(dir, "out"), "")
			err := (&release.ImagesCmd{Artifacts: artFile}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.wantStdout)
		})
	}
}

func TestComputeImageTags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		tag      string
		required string
		existing []string
		want     []string
		wantErr  bool
	}{
		{name: "does not move major or latest backwards", tag: "v1.2.4", required: "staging-1", existing: []string{"staging-1", "v1.2.3", "v1.3.0"}, want: []string{"v1.2.4", "v1.2"}},
		{name: "advances minor major and latest", tag: "v1.3.0", required: "staging-1", existing: []string{"staging-1", "v1.2.3"}, want: []string{"v1.3.0", "v1.3", "v1", "latest"}},
		{name: "prerelease emits only exact tag", tag: "v2.0.0-rc.1", want: []string{"v2.0.0-rc.1"}},
		{name: "missing required tag fails", tag: "v1.0.0", required: "missing", existing: []string{"v0.9.0"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := release.ComputeImageTags(tc.tag, tc.required, tc.existing)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestImageTagsCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		tag        string
		required   string
		stdin      string
		fileText   string
		missing    bool
		wantErr    bool
		wantStdout string
	}{
		{name: "reads existing tags from stdin", tag: "v1.0.0", required: "staging-1", stdin: "staging-1\nv0.9.0\n", wantStdout: "v1.0.0\nv1.0\nv1\nlatest\n"},
		{name: "reads existing tags from file", tag: "v1.0.1", required: "staging-1", fileText: "staging-1\nv1.0.0\n", wantStdout: "latest"},
		{name: "missing existing file fails", tag: "v1.0.0", missing: true, wantErr: true},
		{name: "invalid semver fails", tag: "not-semver", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			exFile := ""
			if tc.missing {
				exFile = filepath.Join(dir, "missing.txt")
			} else if tc.fileText != "" {
				exFile = filepath.Join(dir, "existing.txt")
				require.NoError(t, os.WriteFile(exFile, []byte(tc.fileText), 0o600))
			}

			rt, stdout, _ := makeRT(tc.stdin, "", "")
			err := (&release.ImageTagsCmd{Tag: tc.tag, RequiredTag: tc.required, ExistingFile: exFile}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.wantStdout)
		})
	}
}

func TestCheckVersionCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		cmd        release.CheckVersionCmd
		wantErr    bool
		wantStdout string
	}{
		{name: "matching prefixed version", cmd: release.CheckVersionCmd{Expected: "1.2.3", Actual: "semaffore 1.2.3", Prefix: "semaffore"}, wantStdout: "semaffore 1.2.3"},
		{name: "matching bare version", cmd: release.CheckVersionCmd{Expected: "1.2.3", Actual: "1.2.3"}},
		{name: "mismatched version fails", cmd: release.CheckVersionCmd{Expected: "1.2.3", Actual: "semaffore 0.1.0", Prefix: "semaffore"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			rt, stdout, _ := makeRT("", "", "")
			err := tc.cmd.Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			if tc.wantStdout != "" {
				assert.Contains(t, stdout.String(), tc.wantStdout)
			}
		})
	}
}

func TestSelectSnapshotImage(t *testing.T) {
	t.Parallel()

	repo := "ghcr.io/blackbirdworks/semaffore"
	tests := []struct {
		name    string
		images  []string
		want    string
		wantErr bool
	}{
		{name: "selects single matching arch", images: []string{repo + ":staging-1.0.0-arm64", repo + ":staging-1.0.0-amd64"}, want: repo + ":staging-1.0.0-amd64"},
		{name: "rejects ambiguous matches", images: []string{repo + ":staging-1-amd64", repo + ":staging-2-amd64"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := release.SelectSnapshotImage(repo, "staging-", "amd64", tc.images)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestSnapshotImageCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		stdin      string
		fileText   string
		missing    bool
		arch       string
		wantErr    bool
		wantStdout string
	}{
		{name: "reads from stdin", stdin: "ghcr.io/o/app:staging-1-amd64\n", arch: "amd64", wantStdout: "ghcr.io/o/app:staging-1-amd64\n"},
		{name: "reads from input file", fileText: "ghcr.io/o/app:staging-1-arm64\n", arch: "arm64", wantStdout: "arm64"},
		{name: "missing input file fails", arch: "amd64", missing: true, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			inFile := ""
			if tc.missing {
				inFile = filepath.Join(dir, "missing.txt")
			} else if tc.fileText != "" {
				inFile = filepath.Join(dir, "snap.txt")
				require.NoError(t, os.WriteFile(inFile, []byte(tc.fileText), 0o600))
			}

			rt, stdout, _ := makeRT(tc.stdin, "", "")
			err := (&release.SnapshotImageCmd{Repo: "ghcr.io/o/app", Arch: tc.arch, Prefix: "staging-", Input: inFile}).Run(rt)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.wantStdout)
		})
	}
}
