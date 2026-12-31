// Package drivercheck verifies an ofrep-providers driver image against the HTTP driver contract.
package drivercheck

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// Cmd runs the driver contract self-check.
type Cmd struct {
	Image         string        `help:"Docker image reference of the driver to start and check." name:"image"`
	BaseURL       string        `help:"Base URL of an already-running driver (skips Docker lifecycle)." name:"base-url"`
	Kinds         []string      `help:"Expected provider kinds to verify (comma-separated or repeated)." name:"kinds"`
	Lock          string        `help:"Explicit lockfile path to verify reported SDK versions against." name:"lock"`
	Root          string        `help:"Repository root containing <driver>/ lockfiles when --lock is empty." name:"root"`
	ProvidersOut  string        `help:"Write the compact providers JSON array to this file on success." name:"providers-out"`
	Docker        string        `default:"docker" env:"TOOLKIT_DOCKER" help:"Docker executable." name:"docker"`
	JSON          bool          `help:"Write the check report as JSON on stdout." name:"json"`
	Sequential    bool          `help:"Run provider kind checks sequentially instead of concurrently." name:"sequential"`
	HealthTimeout time.Duration `default:"120s" help:"Maximum time to wait for container health." name:"health-timeout"`
	PollInterval  time.Duration `default:"1s" help:"Delay between container health polls." name:"poll-interval"`
	EventTimeout  time.Duration `default:"30s" help:"Maximum time to wait for change or tracking events." name:"event-timeout"`
	LongPollMs    int           `default:"500" help:"Long-poll wait duration (ms) for kinds without change events." name:"long-poll-ms"`
	FlipDelay     time.Duration `default:"1s" help:"Delay before flipping the fake relay flag for change events." name:"flip-delay"`
}

// Run starts the fake relay, optionally runs the driver image in Docker, executes all checks,
// and exits 1 on any failed check or 2 on usage errors.
func (c *Cmd) Run(rt *runtime.Runtime) error {
	if c.Image == "" && c.BaseURL == "" {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  errors.New("either --image or --base-url is required"),
		}
	}
	relay, err := newFakeRelay()
	if err != nil {
		return fmt.Errorf("start fake relay: %w", err)
	}
	defer relay.close()

	base := c.BaseURL
	if base == "" {
		dockerBin := c.Docker
		if dockerBin == "" {
			dockerBin = "docker"
		}
		port, pErr := freeLocalPort()
		if pErr != nil {
			return fmt.Errorf("allocate port: %w", pErr)
		}
		cid, sErr := startContainer(rt.Ctx, dockerBin, c.Image, port)
		if sErr != nil {
			return sErr
		}
		defer removeContainer(rt.Ctx, dockerBin, cid)

		if hErr := c.waitHealthy(rt.Ctx, dockerBin, cid); hErr != nil {
			dumpLogs(rt, dockerBin, cid)
			return hErr
		}
		base = fmt.Sprintf("http://127.0.0.1:%d", port)
	}

	rep, health, err := c.runContract(rt.Ctx, base, relay)
	if err != nil {
		return err
	}
	if rep.Failed == 0 && c.ProvidersOut != "" {
		data, mErr := json.Marshal(health.Providers)
		if mErr != nil {
			return fmt.Errorf("marshal providers: %w", mErr)
		}
		if wErr := os.WriteFile(c.ProvidersOut, data, 0o600); wErr != nil {
			return fmt.Errorf("write --providers-out %s: %w", c.ProvidersOut, wErr)
		}
	}
	if err := c.writeReport(rt, rep); err != nil {
		return err
	}
	if rep.Failed > 0 {
		return &runtime.ExitError{
			Code:    runtime.ExitFailure,
			Err:     fmt.Errorf("%d driver-check assertion(s) failed", rep.Failed),
			Printed: !c.JSON,
		}
	}
	return nil
}

func (c *Cmd) writeReport(rt *runtime.Runtime, rep Report) error {
	if c.JSON {
		enc := json.NewEncoder(rt.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	for _, r := range rep.Results {
		state := "ok  "
		if !r.OK {
			state = "FAIL"
		}
		if r.Detail != "" {
			_, _ = fmt.Fprintf(rt.Stdout, "%s %s: %s\n", state, r.Check, r.Detail)
		} else {
			_, _ = fmt.Fprintf(rt.Stdout, "%s %s\n", state, r.Check)
		}
	}
	return nil
}

func startContainer(ctx context.Context, dockerBin, image string, port int) (string, error) {
	out, err := proc.Command(ctx, dockerBin, "run", "-d", "--network", "host",
		"-e", fmt.Sprintf("PORT=%d", port), image).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("start container %s: %w: %s", image, err, strings.TrimSpace(string(out)))
	}
	cid := strings.TrimSpace(string(out))
	if cid == "" {
		return "", fmt.Errorf("docker run %s returned empty container id", image)
	}
	return cid, nil
}

func removeContainer(parent context.Context, dockerBin, cid string) {
	ctx, cancel := proc.CleanupContext(parent, 15*time.Second)
	defer cancel()
	cmd := proc.Command(ctx, dockerBin, "rm", "-f", cid)
	cmd.StopTimeout = 2 * time.Second
	_ = cmd.Run()
}

func dumpLogs(rt *runtime.Runtime, dockerBin, cid string) {
	ctx, cancel := proc.CleanupContext(rt.Ctx, 10*time.Second)
	defer cancel()
	out, err := proc.Command(ctx, dockerBin, "logs", "--tail", "80", cid).CombinedOutput()
	if err == nil && len(out) > 0 {
		_, _ = rt.Stderr.Write(out)
	}
}

func (c *Cmd) waitHealthy(ctx context.Context, dockerBin, cid string) error {
	deadline := time.Now().Add(c.HealthTimeout)
	for {
		out, err := proc.Command(ctx, dockerBin, "inspect", "-f",
			"{{.State.Health.Status}} {{.Config.User}}", cid).Output()
		if err != nil {
			return fmt.Errorf("inspect container %s: %w", cid, err)
		}
		fields := strings.Fields(string(out))
		if len(fields) >= 1 && fields[0] == "healthy" {
			if len(fields) < 2 || !strings.HasPrefix(fields[1], "10001") {
				return fmt.Errorf("container user must start with 10001, got %v", fields)
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("container %s did not become healthy: %v", cid, fields)
		}
		if c.PollInterval > 0 {
			timer := time.NewTimer(c.PollInterval)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	}
}
