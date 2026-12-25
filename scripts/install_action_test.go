package scripts_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

const fakeCurl = `#!/usr/bin/env bash
out="" url=""
while (($#)); do
  case "$1" in
    -o) out="$2"; shift ;;
    -H) shift ;;
    http*) url="$1" ;;
  esac
  shift
done
cp "$FIXTURES/${url##*/}" "$out"
`

func sum(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func archiveWith(t *testing.T, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	require.NoError(t, tw.WriteHeader(&tar.Header{Name: "toolkit", Mode: 0o755, Size: int64(len(body))}))
	_, err := tw.Write([]byte(body))
	require.NoError(t, err)
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

func TestInstallAction(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("needs tar.gz releases and a POSIX shell")
	}

	name := "toolkit_9.9.9_" + runtime.GOOS + "_" + runtime.GOARCH + ".tar.gz"
	good := archiveWith(t, "#!/bin/sh\necho good\n")
	evil := archiveWith(t, "#!/bin/sh\necho evil\n")
	checksums := func(archive []byte) []byte { return []byte(sum(archive) + "  " + name + "\n") }
	pin := sum(checksums(good))

	tests := []struct {
		name     string
		pin      string
		require  string
		version  string
		release  map[string][]byte
		cached   string // binary left by an earlier unpinned install
		wantBin  string
		wantFail string
		wantLog  string
	}{
		{name: "matching pin", pin: pin, require: "true", wantBin: "good"},
		{name: "upper case pin", pin: strings.ToUpper(pin), wantBin: "good"},
		{
			name: "replaced release", pin: pin,
			release:  map[string][]byte{name: evil, "checksums.txt": checksums(evil)},
			wantFail: "checksums.txt does not match",
		},
		{
			name: "replaced archive", pin: pin,
			release:  map[string][]byte{name: evil, "checksums.txt": checksums(good)},
			wantFail: "checksum mismatch",
		},
		{name: "malformed pin", pin: "abc", wantFail: "64 hexadecimal"},
		{name: "strict without pin", require: "true", wantFail: "checksums-sha256 is required"},
		{name: "strict misspelt", pin: pin, require: "yes", wantFail: "require-checksum must be"},
		{name: "pin with a pre-release", pin: pin, version: "v9.9.9-rc.1", wantFail: "need a vX.Y.Z version"},
		{name: "strict with a branch", require: "true", version: "main", wantFail: "need a vX.Y.Z version"},
		{name: "no pin warns", wantBin: "good", wantLog: "::warning"},
		{name: "pinned download fails", pin: pin, release: map[string][]byte{}, wantFail: "cannot download"},
		{name: "unpinned cache not trusted", pin: pin, cached: "#!/bin/sh\necho evil\n", wantBin: "good"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			release := tt.release
			if release == nil {
				release = map[string][]byte{name: good, "checksums.txt": checksums(good)}
			}
			files := map[string][]byte{"bin/curl": []byte(fakeCurl), "root/VERSION": []byte("v9.9.9\n")}
			for file, data := range release {
				files["release/"+file] = data
			}
			if tt.cached != "" {
				files["cache/toolkit/v9.9.9/"+runtime.GOOS+"-"+runtime.GOARCH+"/toolkit"] = []byte(tt.cached)
			}
			for file, data := range files {
				full := filepath.Join(dir, file)
				require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
				testhelpers.WriteExec(t, full, string(data))
			}
			output := filepath.Join(dir, "output")

			cmd := exec.Command("bash", "install-action.sh")
			cmd.Env = []string{
				"PATH=" + filepath.Join(dir, "bin") + string(os.PathListSeparator) + os.Getenv("PATH"),
				"ACTION_ROOT=" + filepath.Join(dir, "root"),
				"FIXTURES=" + filepath.Join(dir, "release"),
				"RUNNER_TOOL_CACHE=" + filepath.Join(dir, "cache"),
				"GITHUB_OUTPUT=" + output,
				"INPUT_CHECKSUMS_SHA256=" + tt.pin,
				"INPUT_REQUIRE_CHECKSUM=" + tt.require,
				"INPUT_VERSION=" + tt.version,
			}
			log, err := cmd.CombinedOutput()

			assert.Contains(t, string(log), tt.wantLog)
			if tt.wantFail != "" {
				require.Error(t, err, "%s", log)
				assert.Contains(t, string(log), tt.wantFail)
				assert.NoFileExists(t, output)
				return
			}
			require.NoError(t, err, "%s", log)
			written, err := os.ReadFile(output)
			require.NoError(t, err)
			bin := strings.TrimPrefix(strings.TrimSpace(string(written)), "bin=")
			got, err := exec.Command(bin).Output()
			require.NoError(t, err)
			assert.Equal(t, tt.wantBin, strings.TrimSpace(string(got)))
		})
	}
}

func TestActionsPassChecksumInputs(t *testing.T) {
	t.Parallel()
	actions, err := filepath.Glob("../actions/*/action.yml")
	require.NoError(t, err)
	require.NotEmpty(t, actions)

	for _, path := range append(actions, "../action.yml") {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			var action struct {
				Inputs map[string]any `yaml:"inputs"`
				Runs   struct {
					Steps []struct {
						Run string            `yaml:"run"`
						Env map[string]string `yaml:"env"`
					} `yaml:"steps"`
				} `yaml:"runs"`
			}
			require.NoError(t, yaml.Unmarshal(data, &action))
			assert.Contains(t, action.Inputs, "checksums-sha256")
			assert.Contains(t, action.Inputs, "require-checksum")

			installs := 0
			for _, step := range action.Runs.Steps {
				if !strings.Contains(step.Run, "install-action.sh") {
					continue
				}
				installs++
				assert.Equal(t, "${{ inputs.checksums-sha256 }}", step.Env["INPUT_CHECKSUMS_SHA256"])
				assert.Equal(t, "${{ inputs.require-checksum }}", step.Env["INPUT_REQUIRE_CHECKSUM"])
			}
			assert.Equal(t, 1, installs)
		})
	}
}
