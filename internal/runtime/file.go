package runtime

import (
	"io"
	"os"
	"path/filepath"
)

// CopyFile copies src to dst atomically via a temporary sibling file and applies mode.
func CopyFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	// a new name each time: no file beside dst is ever written over
	out, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".tmp-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	_, cpErr := io.Copy(out, in)
	chErr := out.Chmod(mode)
	clErr := out.Close()
	if cpErr != nil {
		_ = os.Remove(tmp)
		return cpErr
	}
	if chErr != nil {
		_ = os.Remove(tmp)
		return chErr
	}
	if clErr != nil {
		_ = os.Remove(tmp)
		return clErr
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}
