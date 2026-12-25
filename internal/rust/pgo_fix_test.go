package rust_test

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/rust"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

const musl = "x86_64-unknown-linux-musl"

func shipCmd(t *testing.T, dir string) *rust.ShipCmd {
	t.Helper()
	pre := filepath.Join(dir, "prebuilt")
	for _, triple := range []string{x86, arm, musl} {
		writeFile(t, filepath.Join(pre, triple, "app"), "plain")
	}
	writeFile(t, filepath.Join(dir, "arm-raw", "a.profraw"), "raw")
	return &rust.ShipCmd{
		CrossRawDir: filepath.Join(dir, "arm-raw"), Prebuilt: pre, Unchecked: filepath.Join(dir, "unchecked"),
		Aside: filepath.Join(dir, "aside"), NativeTarget: x86 + ".2.36", CrossTarget: arm + ".2.36",
		Package: "app", Workload: fakeWorkload(t, dir), Builder: "zigbuild", MissingLimit: 200, Dir: dir,
		TargetDir: filepath.Join(dir, "target"), Cargo: testdata(t, "cargo"), Rustc: testdata(t, "rustc"),
		LLVMProfdata: testdata(t, "llvm-profdata"),
	}
}

func TestShipUsageErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		change  func(*rust.ShipCmd)
		wantErr string
	}{
		{
			name:    "wrong prebuilt",
			change:  func(c *rust.ShipCmd) { c.Prebuilt += "-nothing" },
			wantErr: "no plain binary",
		},
		{name: "wrong binary", change: func(c *rust.ShipCmd) { c.Binary = "other" }, wantErr: "no plain binary"},
		{
			name:    "wrong native triple",
			change:  func(c *rust.ShipCmd) { c.NativeTarget = "x" },
			wantErr: "no plain binary",
		},
		{name: "wrong cross triple", change: func(c *rust.ShipCmd) { c.CrossTarget = "x" }, wantErr: "no plain binary"},
		{
			name:    "no workload file",
			change:  func(c *rust.ShipCmd) { c.Workload += ".nothing" },
			wantErr: "read workload",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := shipCmd(t, t.TempDir())
			tc.change(cmd)
			rt, _, _ := makeRT("")
			err := cmd.Run(rt)
			require.ErrorContains(t, err, tc.wantErr)
			assert.Equal(t, runtime.ExitUsage, runtime.ExitCodeOf(err))
		})
	}
}

// Any way --unchecked reaches the plain binaries is refused before a file is removed or written.
func TestShipUncheckedOverlapsPrebuilt(t *testing.T) {
	t.Parallel()

	link := func(t *testing.T, target, name string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Dir(name), 0o755))
		require.NoError(t, os.RemoveAll(name))
		require.NoError(t, os.Symlink(target, name))
	}
	tests := []struct {
		name   string
		change func(t *testing.T, c *rust.ShipCmd)
	}{
		{name: "the same directory", change: func(_ *testing.T, c *rust.ShipCmd) { c.Unchecked = c.Prebuilt }},
		{name: "a link to it", change: func(t *testing.T, c *rust.ShipCmd) {
			t.Helper()
			link(t, c.Prebuilt, c.Unchecked)
		}},
		{name: "a child of it", change: func(t *testing.T, c *rust.ShipCmd) {
			t.Helper()
			c.Unchecked = filepath.Join(c.Prebuilt, "unchecked")
			writeFile(t, filepath.Join(c.Unchecked, arm, "app"), "earlier")
		}},
		{name: "a parent of it", change: func(_ *testing.T, c *rust.ShipCmd) {
			c.Unchecked = filepath.Dir(c.Prebuilt)
		}},
		{name: "a relative path into it", change: func(t *testing.T, c *rust.ShipCmd) {
			t.Helper()
			cwd, err := os.Getwd()
			require.NoError(t, err)
			c.Unchecked, err = filepath.Rel(cwd, filepath.Join(c.Prebuilt, "sub"))
			require.NoError(t, err)
		}},
		{name: "a link to a directory still to be made in it", change: func(t *testing.T, c *rust.ShipCmd) {
			t.Helper()
			link(t, filepath.Join("prebuilt", "later"), c.Unchecked)
		}},
		{name: "its cross directory is linked into it", change: func(t *testing.T, c *rust.ShipCmd) {
			t.Helper()
			link(t, filepath.Join(c.Prebuilt, arm), filepath.Join(c.Unchecked, arm))
		}},
		{name: "the candidate is linked to a plain binary", change: func(t *testing.T, c *rust.ShipCmd) {
			t.Helper()
			link(t, filepath.Join(c.Prebuilt, arm, "app"), filepath.Join(c.Unchecked, arm, "app"))
		}},
		{name: "the plain copy is linked to a plain binary", change: func(t *testing.T, c *rust.ShipCmd) {
			t.Helper()
			link(t, filepath.Join(c.Prebuilt, x86, "app"), filepath.Join(c.Unchecked, arm, "app-plain"))
		}},
		{name: "a plain binary directory is linked into it", change: func(t *testing.T, c *rust.ShipCmd) {
			t.Helper()
			moved := filepath.Join(c.Unchecked, arm)
			writeFile(t, filepath.Join(moved, "app"), "plain")
			link(t, moved, filepath.Join(c.Prebuilt, arm))
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := shipCmd(t, t.TempDir())
			tc.change(t, cmd)
			rt, _, _ := makeRT("")
			err := cmd.Run(rt)
			require.ErrorContains(t, err, "--unchecked overlaps --prebuilt")
			assert.Equal(t, runtime.ExitUsage, runtime.ExitCodeOf(err))
			for _, triple := range []string{x86, arm} {
				assert.Equal(t, "plain", readFile(t, filepath.Join(cmd.Prebuilt, triple, "app")))
			}
		})
	}
}

func TestShipEarlierCandidateStays(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		file string
	}{
		{name: "optimised", file: "app"},
		{name: "plain copy", file: "app-plain"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := shipCmd(t, t.TempDir())
			locked := filepath.Join(cmd.Unchecked, arm)
			writeFile(t, filepath.Join(locked, tc.file), "earlier")
			require.NoError(t, os.Chmod(locked, 0o555))
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
			rt, _, _ := makeRT("")
			require.ErrorContains(t, cmd.Run(rt), "remove the earlier candidate")
		})
	}
}

func TestShipFallbacks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// setup prepares the workspace and may change the command
		setup      func(t *testing.T, dir string, c *rust.ShipCmd)
		want       []string
		wantNative string
	}{
		{
			name:       "native target is not this machine",
			setup:      func(_ *testing.T, _ string, c *rust.ShipCmd) { c.NativeTarget = musl },
			wantNative: "plain",
			want: []string{
				"::warning title=PGO::" + musl + ": the profile-optimised build failed: --native-target " + musl +
					" is not this machine (" + x86 + ")",
				musl + ": no optimised binary, the PLAIN build ships",
				arm + ": built with the profile, not run yet",
			},
		},
		{
			name:       "no rustc",
			setup:      func(_ *testing.T, dir string, c *rust.ShipCmd) { c.Rustc = filepath.Join(dir, "none") },
			wantNative: "plain",
			want:       []string{x86 + ": the profile-optimised build failed: detect rust host triple"},
		},
		{
			name:       "plain binary cannot be put aside",
			setup:      func(t *testing.T, _ string, c *rust.ShipCmd) { t.Helper(); writeFile(t, c.Aside, "file") },
			wantNative: "optimised-" + x86 + "\n",
			want:       []string{x86 + ": the plain binary was not kept", x86 + ": ships the profile-optimised"},
		},
		{
			// the last line of the log is then a success note of the step before
			name: "the workload cannot be started",
			setup: func(t *testing.T, _ string, c *rust.ShipCmd) {
				t.Helper()
				writeFile(t, c.Workload, "run: [no-such-workload]\n")
			},
			wantNative: "plain",
			want: []string{
				x86 + ": the profile-optimised build failed: workload failed: " + `exec: "no-such-workload"`,
			},
		},
		{
			name: "the cross profiles cannot be merged",
			setup: func(t *testing.T, dir string, c *rust.ShipCmd) {
				t.Helper()
				c.LLVMProfdata = writeFile(t, filepath.Join(dir, "profdata"), "#!/bin/sh\n"+
					`case "$*" in *arm-raw*) echo "error: bad profile" >&2; exit 1;; esac`+"\n"+
					`echo merged > "$3"`+"\n")
				require.NoError(t, os.Chmod(c.LLVMProfdata, 0o755))
			},
			wantNative: "optimised-" + x86 + "\n",
			want:       []string{arm + ": the profile-optimised build failed: error: bad profile"},
		},
		{
			name:       "unchecked cannot be written",
			setup:      func(t *testing.T, _ string, c *rust.ShipCmd) { t.Helper(); writeFile(t, c.Unchecked, "file") },
			wantNative: "optimised-" + x86 + "\n",
			want:       []string{"::warning title=PGO::" + arm + ": the optimised binary was not kept for its check"},
		},
		{
			name: "only the plain cross copy fails",
			setup: func(t *testing.T, _ string, c *rust.ShipCmd) {
				t.Helper()
				writeFile(t, filepath.Join(c.Unchecked, arm, "app-plain", "in-the-way"), "x")
			},
			wantNative: "optimised-" + x86 + "\n",
			want:       []string{arm + ": the plain binary was not kept beside the optimised one"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			cmd := shipCmd(t, dir)
			tc.setup(t, dir, cmd)
			rt, stdout, _ := makeRT("")
			require.NoError(t, cmd.Run(rt))
			assert.Equal(t, tc.wantNative, readFile(t, filepath.Join(cmd.Prebuilt, x86, "app")))
			assert.Equal(t, "plain", readFile(t, filepath.Join(cmd.Prebuilt, musl, "app")))
			for _, want := range tc.want {
				assert.Contains(t, stdout.String(), want)
			}
		})
	}
}

// Without --require-outcome a missing plain binary is a warning: the step that should have made it may have
// failed softly. With it, and for a wrong path, it is a usage error.
func TestAdoptNothingToReplace(t *testing.T) {
	t.Parallel()

	success, failed := "success", "failure"
	tests := []struct {
		name     string
		prebuilt string
		triple   string
		outcome  *string
		want     string
		wantErr  string
	}{
		{
			name: "one triple", triple: x86,
			want: "::warning title=PGO::" + x86 + ": no plain binary \"app\" under --prebuilt ",
		},
		{name: "no triple at all", want: "::warning title=PGO::no plain binary \"app\" under --prebuilt "},
		{name: "required outcome succeeded", triple: x86, outcome: &success, wantErr: "no plain binary"},
		{name: "required outcome succeeded and no triple", outcome: &success, wantErr: "no plain binary"},
		{name: "required outcome failed", triple: x86, outcome: &failed, want: "the PLAIN build ships"},
		{name: "wrong path", prebuilt: "nothing-here", triple: x86, wantErr: "--prebuilt"},
		{name: "wrong path without a triple", prebuilt: "nothing-here", wantErr: "--prebuilt"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			rt, stdout, _ := makeRT("")
			err := (&rust.AdoptCmd{
				Optimised: dir, Prebuilt: filepath.Join(dir, tc.prebuilt), Name: "app", Triple: tc.triple,
				RequireOutcome: tc.outcome,
			}).Run(rt)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.Equal(t, runtime.ExitUsage, runtime.ExitCodeOf(err))
				assert.False(t, strings.HasSuffix(err.Error(), "for "), err.Error())
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.want)
		})
	}
}

func TestProfileAndBuildForTheHost(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	profile := filepath.Join(dir, "app.profdata")
	rt, stdout, _ := makeRT("")
	require.NoError(t, (&rust.ProfileCmd{
		Package: "app", Out: profile, Workload: fakeWorkload(t, dir), Dir: dir,
		TargetDir: filepath.Join(dir, "target"), Cargo: testdata(t, "cargo"), Rustc: testdata(t, "rustc"),
		LLVMProfdata: testdata(t, "llvm-profdata"),
	}).Run(rt))
	assert.Equal(t, "merged\n", readFile(t, profile))

	out := filepath.Join(dir, "app")
	require.NoError(t, (&rust.BuildCmd{
		Package: "app", Profile: profile, Out: out, Workload: fakeWorkload(t, dir), Dir: dir,
		MissingLimit: 200, TargetDir: filepath.Join(dir, "target"), Cargo: testdata(t, "cargo"),
		Rustc: testdata(t, "rustc"),
	}).Run(rt))
	assert.Equal(t, "optimised-"+x86+"\n", readFile(t, out))
	assert.Contains(t, stdout.String(), "single: 100 req/s by optimised-"+x86)
}

func TestTrainingErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		run     func(t *testing.T, dir string, rt *runtime.Runtime) error
		wantErr string
	}{
		{
			name: "profile without rustc",
			run: func(_ *testing.T, dir string, rt *runtime.Runtime) error {
				return (&rust.ProfileCmd{Out: dir, Rustc: filepath.Join(dir, "none")}).Run(rt)
			},
			wantErr: "detect rust host triple",
		},
		{
			name: "profile with a failing build",
			run: func(t *testing.T, dir string, rt *runtime.Runtime) error {
				t.Helper()
				writeFile(t, filepath.Join(dir, "fail-instrumented-"+x86), "")
				return (&rust.ProfileCmd{
					Package: "app", Out: filepath.Join(dir, "p"), Dir: dir,
					Cargo: testdata(t, "cargo"), Rustc: testdata(t, "rustc"),
				}).Run(rt)
			},
			wantErr: "instrumented build",
		},
		{
			name: "train without rustc",
			run: func(_ *testing.T, dir string, rt *runtime.Runtime) error {
				return (&rust.TrainCmd{Rustc: filepath.Join(dir, "none")}).Run(rt)
			},
			wantErr: "detect rust host triple",
		},
		{
			name: "check without the binary",
			run: func(t *testing.T, dir string, rt *runtime.Runtime) error {
				t.Helper()
				return (&rust.CheckCmd{
					Binary: filepath.Join(dir, "none"), Workload: fakeWorkload(t, dir), Dir: dir,
					Rustc: testdata(t, "rustc"),
				}).Run(rt)
			},
			wantErr: "binary under test",
		},
		{
			name: "prepare fails",
			run: func(t *testing.T, dir string, rt *runtime.Runtime) error {
				t.Helper()
				return (&rust.CheckCmd{
					Binary:   writeFile(t, filepath.Join(dir, "bin"), "x"),
					Workload: writeFile(t, filepath.Join(dir, "w.yaml"), "prepare: [['false']]\nrun: ['true']\n"),
					Dir:      dir, Rustc: testdata(t, "rustc"),
				}).Run(rt)
			},
			wantErr: "prepare the workload",
		},
		{
			name: "check without the workload file",
			run: func(t *testing.T, dir string, rt *runtime.Runtime) error {
				t.Helper()
				return (&rust.CheckCmd{
					Binary: filepath.Join(dir, "none"), Workload: filepath.Join(dir, "none.yaml"),
					Rustc: testdata(t, "rustc"),
				}).Run(rt)
			},
			wantErr: "read workload",
		},
		{
			name: "train with a file as --raw-dir",
			run: func(t *testing.T, dir string, rt *runtime.Runtime) error {
				t.Helper()
				return (&rust.TrainCmd{
					Binary: filepath.Join(dir, "bin"), RawDir: writeFile(t, filepath.Join(dir, "raw"), "x"),
					Rustc: testdata(t, "rustc"),
				}).Run(rt)
			},
			wantErr: "not a directory",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt, _, _ := makeRT("")
			require.ErrorContains(t, tc.run(t, t.TempDir(), rt), tc.wantErr)
		})
	}
}

// A workload that succeeds and leaves a process holding its output has not failed.
func TestWorkloadLeavesAProcessBehind(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	rt, stdout, _ := makeRT("")
	err := (&rust.CheckCmd{
		Binary:      writeFile(t, filepath.Join(dir, "bin"), "x"),
		Workload:    writeFile(t, filepath.Join(dir, "w.yaml"), `run: [bash, -c, "sleep 600 & echo done"]`),
		Dir:         dir,
		Rustc:       testdata(t, "rustc"),
		StopTimeout: 1,
	}).Run(rt)
	require.NoError(t, err)
	assert.Contains(t, stdout.String(), "done")
}

func TestMeasureReportsNoRows(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		rows     string
		want     string
		wantRuns int
	}{
		{name: "none named", want: "not measured, the workload file names no rows"},
		{name: "not a regexp", rows: "'['", want: "not measured, rows: error parsing regexp"},
		{name: "no line matches", rows: "nothing", want: "not measured, the workload failed", wantRuns: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			runs := filepath.Join(dir, "runs")
			workload := "run: [bash, -c, \"echo ran >> " + runs + "\"]\n"
			if tc.rows != "" {
				workload += "rows: " + tc.rows + "\n"
			}
			bin := writeFile(t, filepath.Join(dir, "bin"), "x")
			rt, stdout, _ := makeRT("")
			require.NoError(t, (&rust.MeasureCmd{
				Plain: bin, Optimised: bin, Workload: writeFile(t, filepath.Join(dir, "w.yaml"), workload), Dir: dir,
			}).Run(rt))
			assert.Contains(t, stdout.String(), tc.want)
			assert.Len(t, splitNonEmpty(readFile(t, runs)), tc.wantRuns)
		})
	}
}

func splitNonEmpty(s string) []string {
	var lines []string
	sc := bufio.NewScanner(bytes.NewBufferString(s))
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	return lines
}

func TestMeasureCancelled(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &onReady{cancel: cancel}
	bin := writeFile(t, filepath.Join(dir, "bin"), "x")
	rt, _, _ := makeRT("")
	rt.Ctx, rt.Stdout, rt.Stderr = ctx, out, io.Discard
	// the workload's output is captured, so it says through a named pipe that it runs
	ready := filepath.Join(dir, "ready")
	require.NoError(t, exec.Command("mkfifo", ready).Run())
	workload := "run: [bash, -c, \"echo ran >> " + filepath.Join(dir, "runs") + "; echo > " + ready +
		"; exec sleep 600\"]\nrows: x\n"
	go func() {
		_, _ = os.ReadFile(ready)
		cancel()
	}()
	require.NoError(t, (&rust.MeasureCmd{
		Plain: bin, Optimised: bin, Workload: writeFile(t, filepath.Join(dir, "w.yaml"), workload), Dir: dir,
	}).Run(rt))
	assert.Contains(t, out.buf.String(), "plain against PGO not measured, cancelled")
	assert.NotContains(t, out.buf.String(), "the workload failed")
	assert.Len(t, splitNonEmpty(readFile(t, filepath.Join(dir, "runs"))), 1)
}

func TestMergeAndBuildErrors(t *testing.T) {
	t.Parallel()

	// rustc answers -vV, and --print sysroot as told
	rustc := func(t *testing.T, dir, sysroot string) string {
		t.Helper()
		return testhelpers.WriteExec(t, filepath.Join(dir, "rustc"),
			"#!/bin/sh\nif [ \"$1\" = --print ]; then "+sysroot+"; else echo 'host: h'; fi\n")
	}
	tests := []struct {
		name    string
		run     func(t *testing.T, dir, raw string, rt *runtime.Runtime) error
		wantErr string
	}{
		{
			name: "no sysroot",
			run: func(t *testing.T, dir, raw string, rt *runtime.Runtime) error {
				t.Helper()
				return (&rust.MergeCmd{RawDir: raw, Out: dir, Rustc: rustc(t, dir, "exit 1")}).Run(rt)
			},
			wantErr: "detect rustc sysroot",
		},
		{
			name: "empty sysroot",
			run: func(t *testing.T, dir, raw string, rt *runtime.Runtime) error {
				t.Helper()
				return (&rust.MergeCmd{RawDir: raw, Out: dir, Rustc: rustc(t, dir, "echo")}).Run(rt)
			},
			wantErr: "empty sysroot",
		},
		{
			name: "output below a file",
			run: func(_ *testing.T, _, raw string, rt *runtime.Runtime) error {
				out := filepath.Join(raw, "a.profraw", "p")
				return (&rust.MergeCmd{RawDir: raw, Out: out, LLVMProfdata: "true"}).Run(rt)
			},
			wantErr: "not a directory",
		},
		{
			name: "llvm-profdata fails",
			run: func(_ *testing.T, dir, raw string, rt *runtime.Runtime) error {
				return (&rust.MergeCmd{RawDir: raw, Out: filepath.Join(dir, "p"), LLVMProfdata: "false"}).Run(rt)
			},
			wantErr: "llvm-profdata merge failed",
		},
		{
			name: "llvm-profdata writes nothing",
			run: func(_ *testing.T, dir, raw string, rt *runtime.Runtime) error {
				return (&rust.MergeCmd{RawDir: raw, Out: filepath.Join(dir, "p"), LLVMProfdata: "true"}).Run(rt)
			},
			wantErr: "produced no profile",
		},
		{
			name: "build without rustc",
			run: func(_ *testing.T, dir, raw string, rt *runtime.Runtime) error {
				profile := filepath.Join(raw, "a.profraw")
				return (&rust.BuildCmd{Profile: profile, Rustc: filepath.Join(dir, "none")}).Run(rt)
			},
			wantErr: "detect rust host triple",
		},
		{
			name: "raw directory below a file",
			run: func(t *testing.T, _, raw string, rt *runtime.Runtime) error {
				t.Helper()
				return (&rust.TrainCmd{
					RawDir: filepath.Join(raw, "a.profraw", "d"), Rustc: testdata(t, "rustc"),
				}).Run(rt)
			},
			wantErr: "not a directory",
		},
		{
			name: "check without rustc",
			run: func(_ *testing.T, dir, _ string, rt *runtime.Runtime) error {
				return (&rust.CheckCmd{Rustc: filepath.Join(dir, "none")}).Run(rt)
			},
			wantErr: "detect rust host triple",
		},
		{
			name: "workload is not YAML",
			run: func(t *testing.T, dir, _ string, rt *runtime.Runtime) error {
				t.Helper()
				return (&rust.CheckCmd{
					Workload: writeFile(t, filepath.Join(dir, "w.yaml"), "["), Rustc: testdata(t, "rustc"),
				}).Run(rt)
			},
			wantErr: "parse workload",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			raw := filepath.Join(dir, "raw")
			writeFile(t, filepath.Join(raw, "a.profraw"), "raw")
			rt, _, _ := makeRT("")
			require.ErrorContains(t, tc.run(t, dir, raw, rt), tc.wantErr)
		})
	}
}

// Cancelling a build stops what cargo started, not only cargo.
func TestCancelStopsTheCargoGroup(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cargo := testhelpers.WriteExec(t, filepath.Join(dir, "cargo"),
		"#!/usr/bin/env bash\ntrap '' INT\nsleep 600 &\ntrap 'exit 1' INT\necho ready\nwhile :; do :; done\n")
	// every process of the build holds the write end: the end of the file means they are all gone
	read, write, err := os.Pipe()
	require.NoError(t, err)
	defer read.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt, _, _ := makeRT("")
	rt.Ctx, rt.Stdout, rt.Stderr = ctx, write, write
	done := make(chan error, 1)
	go func() {
		done <- (&rust.InstrumentCmd{
			Target: x86, Package: "app", Out: filepath.Join(dir, "out"), Dir: dir, Cargo: cargo,
			Rustc: testdata(t, "rustc"), StopTimeout: time.Second,
		}).Run(rt)
		_ = write.Close()
	}()
	out := bufio.NewReader(read)
	line, err := out.ReadString('\n')
	require.NoError(t, err)
	require.Equal(t, "ready\n", line)
	cancel()
	_, err = io.ReadAll(out)
	require.NoError(t, err)
	require.ErrorContains(t, <-done, "instrumented build")
}
