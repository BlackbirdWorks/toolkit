// Package bench implements benchmark comparison, proving measurements, and
// PGO training workloads for semaffore and semaphore relays.
package bench

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

const (
	defaultSets    = 100
	defaultFlags   = 20
	defaultMembers = 1000
	defaultPool    = 2000
	defaultPoll    = "30s"
	defaultBucket  = "flags"
	defaultImageS3 = "ghcr.io/blackbirdworks/gopherstack@sha256:9cd6b3321aa64dad172f08b6b18263f234ee23ed92da0e064e4be8d57331447a"
	defaultImageVK = "docker.io/valkey/valkey@sha256:92ba8a0e8a8830667bf251bf1784f154bbe9ac3087d80d2c65463ac079f4397e"
	defaultBaseImg = "debian:stable-slim"
	defaultSetsPub = 8
	defaultClSegs  = 16
	defaultPubFlgs = 4
)

// Cmd groups benchmark subcommands.
type Cmd struct {
	Compare CompareCmd `cmd:"" help:"Compare Go and Rust relays on an HTTP-only OFREP workload."`
	Proving ProvingCmd `cmd:"" help:"Run interleaved before/after measurements for two relay binaries."`
	Train   TrainCmd   `cmd:"" help:"Run the fixed PGO training workload against a relay binary."`
}

// Options holds shared tool paths, addresses, and timing parameters.
type Options struct {
	Docker         string        `default:"docker" env:"TOOLKIT_DOCKER" help:"Docker CLI binary." name:"docker"`
	AWS            string        `default:"aws" help:"AWS CLI binary." name:"aws"`
	Loadgen        string        `default:"target/release/loadgen" env:"LOADGEN" help:"Load generator binary." name:"loadgen"`
	CPUs           string        `default:"0.5" env:"CPUS" help:"Relay container CPU limit." name:"cpus"`
	Mem            string        `default:"250m" env:"MEM" help:"Relay container memory limit." name:"mem"`
	APIAddr        string        `default:"127.0.0.1:18080" help:"Relay listener address." name:"api-addr"`
	ValkeyPort     int           `default:"16379" help:"Valkey TCP port." name:"valkey-port"`
	ProxyPort      int           `default:"16390" help:"Delayed proxy TCP port." name:"proxy-port"`
	ClusterPorts   string        `default:"17000,17001,17002" help:"Comma-separated Valkey cluster ports." name:"cluster-ports"`
	ProcRoot       string        `default:"/proc" help:"Linux procfs root directory." name:"proc-root"`
	ClkTck         float64       `default:"100" help:"Clock ticks per second for procfs CPU accounting." name:"clk-tck"`
	ReadyTimeout   time.Duration `default:"120s" help:"Timeout waiting for /readyz." name:"ready-timeout"`
	PollInterval   time.Duration `default:"50ms" help:"Poll interval waiting for health or readiness." name:"poll-interval"`
	SampleInterval time.Duration `default:"1500ms" help:"Interval between docker stats samples." name:"sample-interval"`
	IdleWait       time.Duration `default:"3s" help:"Wait before sampling idle memory and CPU." name:"idle-wait"`
	S3Timeout      time.Duration `default:"90s" help:"Timeout waiting for S3 change propagation." name:"s3-timeout"`
	S3Poll         time.Duration `default:"250ms" help:"Poll interval waiting for S3 change propagation." name:"s3-poll"`
	Delay          time.Duration `default:"5ms" help:"One-way delay added by the proving proxy." name:"delay"`
	Rounds         int           `default:"2" help:"Number of interleaved proving rounds." name:"rounds"`
	WarmSeconds    int           `default:"5" help:"Warm-up duration in seconds per compare case." name:"warm-seconds"`
	RunSeconds     int           `default:"20" help:"Measured duration in seconds per compare case." name:"run-seconds"`
	Conc           int           `default:"32" help:"Load generator concurrency." name:"conc"`
}

func (o *Options) withDefaults() Options {
	return *o
}

func (o Options) parseClusterPorts() ([]int, error) {
	parts := strings.Split(o.ClusterPorts, ",")
	ports := make([]int, 0, len(parts))
	for _, raw := range parts {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		port, err := strconv.Atoi(trimmed)
		if err != nil || port <= 0 || port > 65535 {
			return nil, fmt.Errorf("invalid cluster port %q", raw)
		}
		ports = append(ports, port)
	}
	if len(ports) == 0 {
		return nil, errors.New("cluster-ports must name at least one port")
	}
	return ports, nil
}

// CompareCmd groups the compare subcommands matching bench/compare/compare.py.
type CompareCmd struct {
	Gen    CompareGenCmd    `cmd:"" help:"Generate flag sets, flags, segments, bootstrap, keys, and members."`
	Up     CompareUpCmd     `cmd:"" help:"Start S3 emulator and Valkey containers, upload files, and seed segments."`
	Relay  CompareRelayCmd  `cmd:"" help:"Run one relay container (go or rust), check parity, and measure."`
	Down   CompareDownCmd   `cmd:"" help:"Remove containers started by up."`
	Report CompareReportCmd `cmd:"" help:"Merge Go and Rust results into RUN/result.md."`
}

// CompareGenCmd generates synthetic benchmark fixtures into Run.
type CompareGenCmd struct {
	Options
	RunDir string `arg:"" help:"Scratch run directory." name:"run"`
}

// Run executes compare gen.
func (c *CompareGenCmd) Run(rt *runtime.Runtime) error {
	return runCompareGen(rt, c.RunDir, c.withDefaults())
}

// CompareUpCmd starts emulator containers and seeds data.
type CompareUpCmd struct {
	Options
	RunDir string `arg:"" help:"Scratch run directory." name:"run"`
}

// Run executes compare up.
func (c *CompareUpCmd) Run(rt *runtime.Runtime) error {
	return runCompareUp(rt, c.RunDir, c.withDefaults())
}

// CompareRelayCmd runs a single relay container, checks equality, and benchmarks it.
type CompareRelayCmd struct {
	Options
	RunDir string `arg:"" help:"Scratch run directory." name:"run"`
	Kind   string `arg:"" help:"Relay kind: go or rust." name:"kind"`
	Binary string `arg:"" help:"Path to relay binary." name:"binary"`
}

// Run executes compare relay.
func (c *CompareRelayCmd) Run(rt *runtime.Runtime) error {
	if c.Kind != "go" && c.Kind != "rust" {
		return &runtime.ExitError{
			Code: runtime.ExitUsage,
			Err:  fmt.Errorf("invalid relay kind %q: want go or rust", c.Kind),
		}
	}
	return runCompareRelay(rt, c.RunDir, c.Kind, c.Binary, c.withDefaults())
}

// CompareDownCmd removes containers recorded in state.json.
type CompareDownCmd struct {
	Options
	RunDir string `arg:"" help:"Scratch run directory." name:"run"`
}

// Run executes compare down.
func (c *CompareDownCmd) Run(rt *runtime.Runtime) error {
	return runCompareDown(rt, c.RunDir, c.withDefaults())
}

// CompareReportCmd writes RUN/result.md and prints it to stdout.
type CompareReportCmd struct {
	Options
	RunDir string `arg:"" help:"Scratch run directory." name:"run"`
}

// Run executes compare report.
func (c *CompareReportCmd) Run(rt *runtime.Runtime) error {
	return runCompareReport(rt, c.RunDir, c.withDefaults())
}

// ProvingCmd groups the proving subcommands matching bench/compare/proving.py.
type ProvingCmd struct {
	Request ProvingRequestCmd `cmd:"" help:"Measure request-path cases across before and after binaries."`
	Public  ProvingPublicCmd  `cmd:"" help:"Measure bulk over public flag sets with a delayed segment store."`
	Cluster ProvingClusterCmd `cmd:"" help:"Measure bulk cache misses on a three-node Valkey cluster."`
	Proxy   ProvingProxyCmd   `cmd:"" help:"Run the delayed TCP proxy standalone."`
}

// ProvingRequestCmd runs request-path before/after measurements.
type ProvingRequestCmd struct {
	Options
	Cases  string `env:"PROVING_CASES" help:"Comma-separated case names to run (all when empty)." name:"cases"`
	RunDir string `arg:"" help:"Scratch run directory." name:"run"`
	Before string `arg:"" help:"Path to before binary." name:"before"`
	After  string `arg:"" help:"Path to after binary." name:"after"`
}

// Run executes proving request.
func (c *ProvingRequestCmd) Run(rt *runtime.Runtime) error {
	opts := c.withDefaults()
	return runProving(rt, "request", c.RunDir, c.Before, c.After, opts,
		func(runDir, before, after string, out io.Writer) error {
			return runProvingRequest(rt, runDir, before, after, c.Cases, out, opts)
		})
}

// ProvingPublicCmd runs public-set delayed-store measurements.
type ProvingPublicCmd struct {
	Options
	RunDir string `arg:"" help:"Scratch run directory." name:"run"`
	Before string `arg:"" help:"Path to before binary." name:"before"`
	After  string `arg:"" help:"Path to after binary." name:"after"`
}

// Run executes proving public.
func (c *ProvingPublicCmd) Run(rt *runtime.Runtime) error {
	opts := c.withDefaults()
	return runProving(rt, "public", c.RunDir, c.Before, c.After, opts,
		func(runDir, before, after string, out io.Writer) error {
			return runProvingPublic(rt, runDir, before, after, out, opts)
		})
}

// ProvingClusterCmd runs three-node Valkey cluster measurements.
type ProvingClusterCmd struct {
	Options
	RunDir string `arg:"" help:"Scratch run directory." name:"run"`
	Before string `arg:"" help:"Path to before binary." name:"before"`
	After  string `arg:"" help:"Path to after binary." name:"after"`
}

// Run executes proving cluster.
func (c *ProvingClusterCmd) Run(rt *runtime.Runtime) error {
	opts := c.withDefaults()
	if _, err := opts.parseClusterPorts(); err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}
	return runProving(rt, "cluster", c.RunDir, c.Before, c.After, opts,
		func(runDir, before, after string, out io.Writer) error {
			return runProvingCluster(rt, runDir, before, after, out, opts)
		})
}

// ProvingProxyCmd runs the standalone delayed TCP proxy.
type ProvingProxyCmd struct {
	Options
}

// Run executes the delayed TCP proxy until the context is cancelled.
func (c *ProvingProxyCmd) Run(rt *runtime.Runtime) error {
	return runDelayedProxy(rt.Ctx, c.withDefaults())
}

// TrainCmd runs the fixed PGO training workload matching bench/compare/train.py.
type TrainCmd struct {
	Options
	RunDir     string `arg:"" help:"Scratch run directory." name:"run"`
	Binary     string `arg:"" help:"Path to instrumented relay binary." name:"binary"`
	LoadgenBin string `arg:"" help:"Path to loadgen binary." name:"loadgen"`
}

// Run executes the PGO training workload.
func (c *TrainCmd) Run(rt *runtime.Runtime) error {
	return runTrain(rt, c.RunDir, c.Binary, c.LoadgenBin, c.withDefaults())
}

func envList(extra ...string) []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+len(extra))
	skip := make(map[string]struct{}, len(extra))
	for _, kv := range extra {
		if k, _, ok := strings.Cut(kv, "="); ok {
			skip[k] = struct{}{}
		}
	}
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if ok {
			if _, drop := skip[k]; drop {
				continue
			}
		}
		out = append(out, kv)
	}
	return append(out, extra...)
}

func writeFileBytes(path string, content []byte, mode os.FileMode) error {
	clean := filepath.Clean(path)
	dir := dirOf(clean)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("create directory for %s: %w", clean, err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open directory %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	base := filepath.Base(clean)
	f, err := root.OpenFile(base, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
	if err != nil {
		return fmt.Errorf("create %s: %w", clean, err)
	}
	if _, err = f.Write(content); err != nil {
		_ = f.Close()
		return fmt.Errorf("write %s: %w", clean, err)
	}
	return f.Close()
}

func writeFileString(path, content string) error {
	return writeFileBytes(path, []byte(content), 0o600)
}

func writeFiles(files [][2]string) error {
	for _, f := range files {
		if err := writeFileString(f[0], f[1]); err != nil {
			return err
		}
	}
	return nil
}

func dirOf(path string) string {
	idx := strings.LastIndexAny(path, `/\`)
	if idx < 0 {
		return "."
	}
	if idx == 0 {
		return path[:1]
	}
	return path[:idx]
}

func copyFile(src, dst string, mode os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("open %s: %w", src, err)
	}
	return writeFileBytes(dst, data, mode)
}
