package release

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// importLinkName is the name under which toolkit runs `release import-binary`.
const importLinkName = "toolkit-import-binary"

// PrebuiltEnvCmd prepares a GoReleaser run that imports prebuilt binaries.
type PrebuiltEnvCmd struct {
	Dir     string `default:"." help:"Repository whose HEAD commit time is used." name:"dir"`
	Toolkit string `help:"Binary the link points at (default: the running one)." name:"toolkit"`
}

// Run creates toolkit-import-binary beside toolkit and writes SOURCE_DATE_EPOCH to GITHUB_ENV.
func (c *PrebuiltEnvCmd) Run(rt *runtime.Runtime) error {
	target := c.Toolkit
	if target == "" {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("find the running binary: %w", err)
		}
		target = onPath(rt, exe)
	}
	target, err := filepath.Abs(target)
	if err != nil {
		return err
	}
	link := filepath.Join(filepath.Dir(target), importLinkName)

	cmd := proc.Command(rt.Ctx, "git", "-C", c.Dir, "log", "-1", "--format=%ct")
	cmd.Stderr = rt.Stderr
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("commit time of HEAD: %w", err)
	}
	epoch := strings.TrimSpace(string(out))
	if _, parseErr := strconv.ParseInt(epoch, 10, 64); parseErr != nil {
		return fmt.Errorf("commit time of HEAD: %q is not a time", epoch)
	}

	// the link is replaced below: a target that is, or goes through, the old link would then point at itself
	if target, err = filepath.EvalSymlinks(target); err != nil {
		return fmt.Errorf("resolve the toolkit binary: %w", err)
	}

	// an existing link is replaced, so the command can run twice; any other file stays
	switch info, statErr := os.Lstat(link); {
	case errors.Is(statErr, fs.ErrNotExist):
	case statErr != nil:
		return statErr
	case info.Mode()&fs.ModeSymlink == 0:
		return fmt.Errorf("%s exists and is not a link", link)
	default:
		if rmErr := os.Remove(link); rmErr != nil {
			return rmErr
		}
	}
	if err = os.Symlink(target, link); err != nil {
		return fmt.Errorf("link %s: %w", importLinkName, err)
	}
	if err = gha.WriteEnv(rt.EnvPath(), "SOURCE_DATE_EPOCH", epoch); err != nil {
		return err
	}
	_, err = fmt.Fprintf(rt.Stdout, "%s -> %s\nSOURCE_DATE_EPOCH=%s\n", link, target, epoch)
	return err
}

// onPath is the PATH entry that is the running binary, as `command -v` gives it, else exe. The link must
// be on PATH, and exe has its symlinks resolved.
func onPath(rt *runtime.Runtime, exe string) string {
	running, err := os.Stat(exe)
	if err != nil {
		return exe
	}
	for _, dir := range filepath.SplitList(gha.Lookup(rt.LookupEnv, "PATH")) {
		candidate := filepath.Join(dir, "toolkit")
		if info, statErr := os.Stat(candidate); statErr == nil && os.SameFile(running, info) {
			return candidate
		}
	}
	return exe
}
