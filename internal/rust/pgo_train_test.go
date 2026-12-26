package rust_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/rust"
)

const (
	x86 = "x86_64-unknown-linux-gnu"
	arm = "aarch64-unknown-linux-gnu"
)

func testdata(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("testdata", name))
	require.NoError(t, err)
	return p
}

func writeFile(t *testing.T, path, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return path
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ""
	}
	require.NoError(t, err)
	return string(data)
}

func fakeWorkload(t *testing.T, dir string) string {
	t.Helper()
	return writeFile(t, filepath.Join(dir, "workload.yaml"), `
env:
  GREETING: hello
prepare:
  - [touch, "{work}/prepared"]
run: [bash, "`+testdata(t, "workload.sh")+`", "{binary}"]
rows: req/s
`)
}

func TestTrainAndCheck(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		binary  string
		stale   bool // a profile of an earlier run is in --raw-dir
		check   bool
		want    string
		wantErr string
	}{
		{name: "train writes a profile", binary: "instrumented", want: "profile gathered on " + x86},
		{name: "train without a profile fails", binary: "silent", wantErr: "wrote no profile"},
		{name: "train ignores an earlier profile", binary: "silent", stale: true, wantErr: "wrote no profile"},
		{
			name: "train adds to earlier profiles", binary: "instrumented", stale: true,
			want: "profile gathered on " + x86,
		},
		{name: "train fails with the workload", binary: "broken", wantErr: "workload failed"},
		{name: "check passes", binary: "optimised", check: true, want: "answered the training workload"},
		{name: "check fails with the workload", binary: "broken", check: true, wantErr: "workload failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			bin := writeFile(t, filepath.Join(dir, "bin"), tc.binary)
			raw := filepath.Join(dir, "raw")
			if tc.stale {
				writeFile(t, filepath.Join(raw, "old.profraw"), "old")
			}
			rt, stdout, _ := makeRT("")
			var err error
			if tc.check {
				err = (&rust.CheckCmd{
					Binary: bin, Workload: fakeWorkload(t, dir), Dir: dir, Rustc: testdata(t, "rustc"),
				}).Run(rt)
			} else {
				err = (&rust.TrainCmd{
					Binary: bin, RawDir: raw, Workload: fakeWorkload(t, dir), Dir: dir, Rustc: testdata(t, "rustc"),
				}).Run(rt)
			}
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, stdout.String(), tc.want)
			assert.Contains(t, stdout.String(), "(hello)")
			if !tc.check {
				assert.Equal(t, "raw\n", readFile(t, filepath.Join(raw, "1.profraw")))
			}
			if tc.stale {
				assert.Equal(t, "old", readFile(t, filepath.Join(raw, "old.profraw")))
			}
		})
	}
}

func TestWorkloadFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		file    string
		wantErr string
	}{
		{name: "unknown key", file: "run: [true]\nrow: x\n", wantErr: "field row not found"},
		{name: "no run", file: "rows: x\n", wantErr: "run is empty"},
		{
			name: "unknown placeholder in run", file: "run: [true, \"{bogus}\"]\n",
			wantErr: "unknown placeholder {bogus}",
		},
		{
			name: "unknown placeholder in prepare", file: "run: [true]\nprepare: [[true, \"{work}/{x}\"]]\n",
			wantErr: "unknown placeholder {x}",
		},
		{
			name: "unknown placeholder in env", file: "run: [true]\nenv:\n  A: \"{binry}\"\n",
			wantErr: "unknown placeholder {binry}",
		},
		{name: "empty prepare", file: "run: [true]\nprepare: [[]]\n", wantErr: "empty prepare"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			rt, _, _ := makeRT("")
			err := (&rust.CheckCmd{
				Binary:   writeFile(t, filepath.Join(dir, "bin"), "x"),
				Workload: writeFile(t, filepath.Join(dir, "w.yaml"), tc.file),
				Dir:      dir,
				Rustc:    testdata(t, "rustc"),
			}).Run(rt)
			require.ErrorContains(t, err, tc.wantErr)
		})
	}
}

// onReady cancels once the workload says it waits.
type onReady struct {
	buf    bytes.Buffer
	cancel context.CancelFunc
}

func (w *onReady) Write(p []byte) (int, error) {
	n, err := w.buf.Write(p)
	if strings.Contains(w.buf.String(), "ready") {
		w.cancel()
	}
	return n, err
}

func TestCancelStopsTheWorkload(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &onReady{cancel: cancel}
	rt, _, _ := makeRT("")
	rt.Ctx, rt.Stdout, rt.Stderr = ctx, out, io.Discard
	err := (&rust.CheckCmd{
		Binary:   writeFile(t, filepath.Join(dir, "bin"), "x"),
		Workload: writeFile(t, filepath.Join(dir, "w.yaml"), `run: [bash, "`+testdata(t, "stop.sh")+`"]`),
		Dir:      dir,
		Rustc:    testdata(t, "rustc"),
	}).Run(rt)
	require.ErrorIs(t, err, context.Canceled)
	assert.Contains(t, out.buf.String(), "stopped cleanly")
}

func TestMeasure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		plain     string
		optimised string
		want      []string
	}{
		{
			name: "both", plain: "a", optimised: "b",
			want: []string{"plain: single: 100 req/s by a ()", "PGO: single: 100 req/s by b ()"},
		},
		{
			name: "no pair", plain: "a",
			want: []string{"plain against PGO not measured, there is no pair of binaries"},
		},
		{
			name: "one fails", plain: "broken", optimised: "b",
			want: []string{"plain: not measured, the workload failed", "PGO: single: 100 req/s by b"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			plain, optimised := filepath.Join(dir, "plain"), filepath.Join(dir, "pgo")
			if tc.plain != "" {
				writeFile(t, plain, tc.plain)
			}
			if tc.optimised != "" {
				writeFile(t, optimised, tc.optimised)
			}
			workload := writeFile(t, filepath.Join(dir, "w.yaml"),
				`run: [bash, "`+testdata(t, "workload.sh")+`", "{binary}"]`+"\nrows: req/s\n")
			sum := filepath.Join(dir, "summary")
			rt, stdout, _ := makeRT(sum)
			err := (&rust.MeasureCmd{Plain: plain, Optimised: optimised, Workload: workload, Dir: dir}).Run(rt)
			require.NoError(t, err)
			for _, want := range tc.want {
				assert.Contains(t, stdout.String(), want)
				assert.Contains(t, readFile(t, sum), want)
			}
		})
	}
}

func TestMeasureReadsStdoutOnly(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	bin := writeFile(t, filepath.Join(dir, "bin"), "a")
	workload := writeFile(t, filepath.Join(dir, "w.yaml"),
		"run: [bash, -c, \"echo 'out: 1 req/s'; echo 'err: 2 req/s' >&2\"]\nrows: req/s\n")
	sum := filepath.Join(dir, "summary")
	rt, stdout, _ := makeRT(sum)
	err := (&rust.MeasureCmd{Plain: bin, Optimised: bin, Workload: workload, Dir: dir}).Run(rt)
	require.NoError(t, err)
	assert.Contains(t, stdout.String(), "out: 1 req/s")
	assert.NotContains(t, stdout.String(), "err: 2 req/s")
	assert.NotContains(t, readFile(t, sum), "err: 2 req/s")
}

func TestShip(t *testing.T) {
	t.Parallel()

	const plain = "plain"
	tests := []struct {
		name          string
		markers       []string
		noCrossRaw    bool
		earlier       bool // an earlier run left its cross candidate in --unchecked
		wantNative    string
		wantUnchecked string
		want          []string
	}{
		{
			name: "both targets", wantNative: "optimised-" + x86 + "\n", wantUnchecked: "optimised-" + arm + "\n",
			want: []string{
				x86 + ": ships the profile-optimised binary",
				arm + ": built with the profile, not run yet",
			},
		},
		{
			name: "native build fails", markers: []string{"fail-optimised-" + x86},
			wantNative: plain, wantUnchecked: "optimised-" + arm + "\n",
			want: []string{
				x86 + ": the profile-optimised build failed: error: optimised build broke for " + x86,
				x86 + ": no optimised binary, the PLAIN build ships",
			},
		},
		{
			name: "native binary does not answer", markers: []string{"broken-optimised-" + x86},
			wantNative: plain, wantUnchecked: "optimised-" + arm + "\n",
			want: []string{x86 + ": the profile-optimised build failed: workload failed: exit status 1 " +
				"(last line of the output: relay did not answer)"},
		},
		{
			name: "cross build fails", markers: []string{"fail-optimised-" + arm},
			wantNative: "optimised-" + x86 + "\n",
			want:       []string{arm + ": the profile-optimised build failed: error:"},
		},
		{
			name: "no cross profile", noCrossRaw: true, wantNative: "optimised-" + x86 + "\n",
			want: []string{arm + ": no profile from the runner of that architecture"},
		},
		{
			name: "earlier candidate, no cross profile", noCrossRaw: true, earlier: true,
			wantNative: "optimised-" + x86 + "\n",
		},
		{
			name: "earlier candidate, cross build fails", markers: []string{"fail-optimised-" + arm}, earlier: true,
			wantNative: "optimised-" + x86 + "\n",
		},
		{
			name: "earlier candidate is replaced", earlier: true,
			wantNative: "optimised-" + x86 + "\n", wantUnchecked: "optimised-" + arm + "\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, m := range tc.markers {
				writeFile(t, filepath.Join(dir, m), "")
			}
			pre := filepath.Join(dir, "prebuilt")
			writeFile(t, filepath.Join(pre, x86, "app"), plain)
			writeFile(t, filepath.Join(pre, arm, "app"), plain)
			if !tc.noCrossRaw {
				writeFile(t, filepath.Join(dir, "arm-raw", "a.profraw"), "raw")
			}
			unchecked, aside := filepath.Join(dir, "unchecked"), filepath.Join(dir, "aside")
			if tc.earlier {
				writeFile(t, filepath.Join(unchecked, arm, "app"), "earlier")
				writeFile(t, filepath.Join(unchecked, arm, "app-plain"), "earlier")
			}
			rt, stdout, _ := makeRT("")
			err := (&rust.ShipCmd{
				CrossRawDir: filepath.Join(dir, "arm-raw"), Prebuilt: pre, Unchecked: unchecked, Aside: aside,
				NativeTarget: x86 + ".2.36", CrossTarget: arm + ".2.36", Package: "app",
				Workload: fakeWorkload(t, dir), Builder: "zigbuild", MissingLimit: 200, Dir: dir,
				TargetDir: filepath.Join(dir, "target"), Cargo: testdata(t, "cargo"), Rustc: testdata(t, "rustc"),
				LLVMProfdata: testdata(t, "llvm-profdata"),
			}).Run(rt)
			require.NoError(t, err)
			assert.Equal(t, tc.wantNative, readFile(t, filepath.Join(pre, x86, "app")))
			assert.Equal(t, plain, readFile(t, filepath.Join(pre, arm, "app")))
			assert.Equal(t, tc.wantUnchecked, readFile(t, filepath.Join(unchecked, arm, "app")))
			wantUncheckedPlain := ""
			if tc.wantUnchecked != "" {
				wantUncheckedPlain = plain
			}
			assert.Equal(t, wantUncheckedPlain, readFile(t, filepath.Join(unchecked, arm, "app-plain")))
			if tc.wantNative != plain {
				assert.Equal(t, plain, readFile(t, filepath.Join(aside, x86, "app-plain")))
			}
			for _, want := range tc.want {
				assert.Contains(t, stdout.String(), want)
			}
		})
	}
}
