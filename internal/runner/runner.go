// Package runner provides hosted GitHub runner maintenance helpers (swap files and disk cleanup).
package runner

import (
	"fmt"
	"os"
	"strings"

	"github.com/blackbirdworks/toolkit/internal/gha"
	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

const bytesPerMB = 1024 * 1024

// Cmd groups runner maintenance subcommands.
type Cmd struct {
	Swap     SwapCmd     `cmd:"" help:"Create and enable a swap file when swap is absent."`
	FreeDisk FreeDiskCmd `cmd:"" help:"Remove preinstalled runner SDKs/images and report space gained." name:"free-disk"`
}

// SwapCmd creates and enables a swap file on Linux runners.
type SwapCmd struct {
	Size      string `default:"16G" help:"Swap file size passed to fallocate -l." name:"size"`
	Path      string `default:"/mnt/swapfile" help:"Swap file path." name:"path"`
	Replace   bool   `help:"Turn off existing swap (swapoff -a) and recreate the swap file." name:"replace"`
	Sudo      bool   `help:"Prefix commands with sudo -n." name:"sudo"`
	ProcSwaps string `default:"/proc/swaps" hidden:"" name:"proc-swaps"`
	SudoBin   string `default:"sudo" hidden:"" name:"sudo-bin"`
}

// Run checks existing swap and optionally creates/enables a new swap file.
func (c *SwapCmd) Run(rt *runtime.Runtime) error {
	if !c.Replace && hasActiveSwap(c.ProcSwaps) {
		_, _ = fmt.Fprintf(rt.Stdout, "swap already active (checked %s); skipping\n", c.ProcSwaps)
		return nil
	}

	run := func(name string, args ...string) error {
		bin := name
		fullArgs := args
		if c.Sudo {
			sudoBin := c.SudoBin
			if sudoBin == "" {
				sudoBin = "sudo"
			}
			bin = sudoBin
			fullArgs = append([]string{"-n", name}, args...)
		}
		cmd := proc.Command(rt.Ctx, bin, fullArgs...)
		cmd.Stdout = rt.Stdout
		cmd.Stderr = rt.Stderr
		return cmd.Run()
	}

	if c.Replace {
		_ = run("swapoff", "-a")
	}
	if err := run("fallocate", "-l", c.Size, c.Path); err != nil {
		return fmt.Errorf("fallocate %s: %w", c.Path, err)
	}
	if err := run("chmod", "0600", c.Path); err != nil {
		return fmt.Errorf("chmod %s: %w", c.Path, err)
	}
	if err := run("mkswap", c.Path); err != nil {
		return fmt.Errorf("mkswap %s: %w", c.Path, err)
	}
	if err := run("swapon", c.Path); err != nil {
		return fmt.Errorf("swapon %s: %w", c.Path, err)
	}
	_, _ = fmt.Fprintf(rt.Stdout, "enabled %s swap at %s\n", c.Size, c.Path)
	return nil
}

func hasActiveSwap(procSwaps string) bool {
	data, err := os.ReadFile(procSwaps)
	if err != nil {
		return false
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return len(lines) > 1
}

// FreeDiskCmd removes selected preinstalled runner paths/images and reports space gained.
type FreeDiskCmd struct {
	Android       bool     `help:"Remove Android SDK (/usr/local/lib/android)." name:"android"`
	Dotnet        bool     `help:"Remove .NET SDK (/usr/share/dotnet)." name:"dotnet"`
	Haskell       bool     `help:"Remove Haskell toolchain (/opt/ghc, /usr/local/.ghcup)." name:"haskell"`
	ToolCache     bool     `help:"Remove hosted tool cache (/opt/hostedtoolcache)." name:"tool-cache"`
	LargePackages bool     `help:"Remove large preinstalled packages (boost, CodeQL)." name:"large-packages"`
	DockerImages  bool     `help:"Prune all Docker images (docker image prune -af)." name:"docker-images"`
	SwapStorage   bool     `help:"Disable swap and remove /mnt/swapfile." name:"swap-storage"`
	Paths         []string `help:"Additional paths to remove (repeatable)." name:"paths"`
	Mount         string   `default:"/" help:"Mount point measured before and after cleanup." name:"mount"`
	Sudo          bool     `help:"Use sudo -n for removals." name:"sudo"`
	DryRun        bool     `help:"Print what would be removed without deleting anything." name:"dry-run"`
	SudoBin       string   `default:"sudo" hidden:"" name:"sudo-bin"`
	DockerBin     string   `default:"docker" hidden:"" name:"docker-bin"`
}

// Run removes selected directories/images, prints freed space, and writes GITHUB_OUTPUT.
func (c *FreeDiskCmd) Run(rt *runtime.Runtime) error {
	var targets []string
	if c.Android {
		targets = append(targets, "/usr/local/lib/android")
	}
	if c.Dotnet {
		targets = append(targets, "/usr/share/dotnet")
	}
	if c.Haskell {
		targets = append(targets, "/opt/ghc", "/usr/local/.ghcup")
	}
	if c.ToolCache {
		targets = append(targets, "/opt/hostedtoolcache")
	}
	if c.LargePackages {
		targets = append(targets, "/usr/local/share/boost", "/opt/hostedtoolcache/CodeQL")
	}
	targets = append(targets, c.Paths...)

	before, _ := freeDiskBytes(c.Mount)
	for _, p := range targets {
		if c.DryRun {
			_, _ = fmt.Fprintf(rt.Stdout, "would remove %s\n", p)
			continue
		}
		if c.Sudo {
			sudoBin := c.SudoBin
			if sudoBin == "" {
				sudoBin = "sudo"
			}
			_ = proc.Command(rt.Ctx, sudoBin, "-n", "rm", "-rf", p).Run()
		} else {
			_ = os.RemoveAll(p)
		}
		_, _ = fmt.Fprintf(rt.Stdout, "removed %s\n", p)
	}
	if c.DockerImages {
		if c.DryRun {
			_, _ = fmt.Fprintln(rt.Stdout, "would run docker image prune -af")
		} else {
			dockerBin := c.DockerBin
			if dockerBin == "" {
				dockerBin = "docker"
			}
			_ = proc.Command(rt.Ctx, dockerBin, "image", "prune", "-af").Run()
		}
	}
	if c.SwapStorage {
		if c.DryRun {
			_, _ = fmt.Fprintln(rt.Stdout, "would run swapoff -a and remove /mnt/swapfile")
		} else if c.Sudo {
			sudoBin := c.SudoBin
			if sudoBin == "" {
				sudoBin = "sudo"
			}
			_ = proc.Command(rt.Ctx, sudoBin, "-n", "swapoff", "-a").Run()
			_ = proc.Command(rt.Ctx, sudoBin, "-n", "rm", "-f", "/mnt/swapfile").Run()
		} else {
			_ = os.Remove("/mnt/swapfile")
		}
	}
	after, _ := freeDiskBytes(c.Mount)
	var freed uint64
	if after > before {
		freed = after - before
	}
	freedMB := freed / bytesPerMB
	_, _ = fmt.Fprintf(rt.Stdout, "disk cleanup: %.1f MiB before -> %.1f MiB after (freed %d MiB)\n",
		float64(before)/bytesPerMB, float64(after)/bytesPerMB, freedMB)
	return gha.WriteOutputs(rt.OutputPath(), map[string]string{
		"freed-bytes": fmt.Sprintf("%d", freed),
		"freed-mb":    fmt.Sprintf("%d", freedMB),
	})
}
