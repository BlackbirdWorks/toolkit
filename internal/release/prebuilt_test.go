package release_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/release"
)

func TestPrebuiltCommands(t *testing.T) {
	t.Parallel()

	t.Run("export copies matching triples and fails on missing triple", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		src := filepath.Join(dir, "dist/app_x86_64-unknown-linux-gnu_v1/app")
		require.NoError(t, os.MkdirAll(filepath.Dir(src), 0o755))
		require.NoError(t, os.WriteFile(src, []byte("bin"), 0o644))

		outDir := filepath.Join(dir, "prebuilt")
		rt, stdout, _ := makeRT("", "", "")
		err := (&release.ExportBinariesCmd{
			Dist:    filepath.Join(dir, "dist"),
			Name:    "app",
			Out:     outDir,
			Triples: []string{"x86_64-unknown-linux-gnu"},
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "x86_64-unknown-linux-gnu:")

		info, sErr := os.Stat(filepath.Join(outDir, "x86_64-unknown-linux-gnu/app"))
		require.NoError(t, sErr)
		assert.NotZero(t, info.Mode()&0o111)

		err = (&release.ExportBinariesCmd{
			Dist:    filepath.Join(dir, "dist"),
			Name:    "app",
			Out:     outDir,
			Triples: []string{"aarch64-unknown-linux-gnu"},
		}).Run(rt)
		require.ErrorContains(t, err, "aarch64-unknown-linux-gnu")
	})

	t.Run("import strips glibc suffix makes 0644 executable and fails cleanly", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		pre := filepath.Join(dir, "pre/x86_64-unknown-linux-gnu/app")
		require.NoError(t, os.MkdirAll(filepath.Dir(pre), 0o755))
		require.NoError(t, os.WriteFile(pre, []byte("bin"), 0o644))

		targetDir := filepath.Join(dir, "target")
		rt, stdout, _ := makeRT("", "", "")
		err := (&release.ImportBinaryCmd{
			From:      filepath.Join(dir, "pre"),
			Name:      "app",
			TargetDir: targetDir,
			Args:      []string{"--", "zigbuild", "--target=x86_64-unknown-linux-gnu.2.36", "--release"},
		}).Run(rt)
		require.NoError(t, err)
		assert.Contains(t, stdout.String(), "x86_64-unknown-linux-gnu:")
		dst := filepath.Join(targetDir, "x86_64-unknown-linux-gnu/release/app")
		info, sErr := os.Stat(dst)
		require.NoError(t, sErr)
		assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())

		// Missing --target fails.
		require.ErrorContains(t, (&release.ImportBinaryCmd{
			From:      filepath.Join(dir, "pre"),
			Name:      "app",
			TargetDir: targetDir,
			Args:      []string{"zigbuild", "--release"},
		}).Run(rt), "no --target")

		// Missing prebuilt binary fails.
		require.ErrorContains(t, (&release.ImportBinaryCmd{
			From:      filepath.Join(dir, "pre"),
			Name:      "app",
			TargetDir: targetDir,
			Args:      []string{"zigbuild", "--target=aarch64-unknown-linux-gnu.2.36"},
		}).Run(rt), "no prebuilt binary")
	})
}
