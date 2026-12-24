package release

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// ExportBinariesCmd copies GoReleaser-built binaries into <out>/<triple>/<name>.
type ExportBinariesCmd struct {
	Dist    string   `default:"dist" help:"GoReleaser dist directory." name:"dist"`
	Name    string   `help:"Binary filename." name:"name" required:""`
	Out     string   `help:"Output prebuilt directory." name:"out" required:""`
	Triples []string `help:"Target triples to export (repeatable)." name:"triple" required:""`
}

// Run locates dist/<name>_<triple>*/<name> for each triple and copies it with mode 0755.
func (c *ExportBinariesCmd) Run(rt *runtime.Runtime) error {
	if len(c.Triples) == 0 {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: errors.New("at least one --triple is required")}
	}
	for _, triple := range c.Triples {
		pattern := filepath.Join(c.Dist, c.Name+"_"+triple+"*", c.Name)
		matches, err := filepath.Glob(pattern)
		if err != nil {
			return fmt.Errorf("glob %s: %w", pattern, err)
		}
		if len(matches) == 0 {
			return fmt.Errorf("no binary built for %s (looked for %s)", triple, pattern)
		}
		dst := filepath.Join(c.Out, triple, c.Name)
		if err := copyExecutable(matches[0], dst); err != nil {
			return fmt.Errorf("export %s: %w", triple, err)
		}
		_, _ = fmt.Fprintf(rt.Stdout, "%s: %s\n", triple, dst)
	}
	return nil
}

// ImportBinaryCmd stands in for `cargo zigbuild` during publish, placing prebuilt binaries
// into <target-dir>/<triple>/release/<name> with mode 0755 without compiling.
type ImportBinaryCmd struct {
	From      string   `env:"TOOLKIT_PREBUILT,PREBUILT,SEMAFFORE_PREBUILT" help:"Directory containing <triple>/<name> prebuilt binaries." name:"from" required:""`
	Name      string   `env:"TOOLKIT_BINARY_NAME,PREBUILT_NAME" help:"Binary filename." name:"name" required:""`
	TargetDir string   `default:"target" help:"Cargo target directory." name:"target-dir"`
	Args      []string `arg:"" optional:"" help:"Arguments passed by GoReleaser (must include --target=<triple>[.<glibc>])." passthrough:"partial"`
}

// Run parses --target=<triple>[.<glibc>] from Args and installs the matching prebuilt binary.
func (c *ImportBinaryCmd) Run(rt *runtime.Runtime) error {
	args := c.Args
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	triple := ""
	for i := 0; i < len(args); i++ {
		if rest, ok := strings.CutPrefix(args[i], "--target="); ok {
			triple, _, _ = strings.Cut(rest, ".")
			break
		}
		if args[i] == "--target" && i+1 < len(args) {
			triple, _, _ = strings.Cut(args[i+1], ".")
			break
		}
	}
	if triple == "" {
		return fmt.Errorf("no --target in the arguments: %s", strings.Join(args, " "))
	}
	src := filepath.Join(c.From, triple, c.Name)
	info, err := os.Stat(src)
	if err != nil || info.IsDir() {
		return fmt.Errorf("no prebuilt binary for %s in %s", triple, c.From)
	}
	dst := filepath.Join(c.TargetDir, triple, "release", c.Name)
	if err := copyExecutable(src, dst); err != nil {
		return fmt.Errorf("import %s: %w", triple, err)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "%s: %s\n", triple, dst)
	return nil
}

func copyExecutable(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Chmod(0o755); err != nil {
		_ = out.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}
