//go:build !windows

package golang_test

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/blackbirdworks/toolkit/internal/golang"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func BenchmarkPGOCollect(b *testing.B) {
	dir := b.TempDir()
	cfgPath := filepath.Join(dir, "collect.yaml")
	cfgYAML := `package: ./pkg
focus: relay/
groups:
  - name: g1
    pattern: ^TestG1$
  - name: g2
    pattern: ^TestG2$
  - name: g3
    pattern: ^TestG3$
  - name: g4
    pattern: ^TestG4$
`
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		b.Fatal(err)
	}
	fakeGo := filepath.Join(dir, "fake-go")
	testhelpers.WriteExec(b, fakeGo, `#!/bin/sh
if [ "$1" = "test" ]; then
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-cpuprofile" ]; then echo "prof" > "$arg"; fi
    prev="$arg"
  done
  exit 0
fi
if [ "$1" = "tool" ] && [ "$2" = "pprof" ]; then
  sleep 0.02
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-output" ]; then echo "merged" > "$arg"; fi
    prev="$arg"
  done
  echo "Duration: 1s, Total samples = 1s (100%)"
  exit 0
fi
exit 1
`)
	rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}
	outProf := filepath.Join(dir, "out.pgo")

	b.Run("Sequential", func(b *testing.B) {
		prev := goruntime.GOMAXPROCS(1)
		defer goruntime.GOMAXPROCS(prev)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := (&golang.CollectCmd{
				Config: cfgPath,
				Out:    outProf,
				Dir:    dir,
				GoCmd:  fakeGo,
			}).Run(rt); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := (&golang.CollectCmd{
				Config: cfgPath,
				Out:    outProf,
				Dir:    dir,
				GoCmd:  fakeGo,
			}).Run(rt); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkPGOOverlap(b *testing.B) {
	dir := b.TempDir()
	fakeGo := filepath.Join(dir, "fake-go")
	testhelpers.WriteExec(b, fakeGo, `#!/bin/sh
sleep 0.02
printf '      flat  flat%%   sum%%        cum   cum%%\n'
printf '     10ms  50%%  50%%      10ms  50%%  pkg.A\n'
printf '     10ms  50%% 100%%      10ms 100%%  pkg.B\n'
`)
	rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}

	b.Run("Sequential", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			for _, prof := range []string{"a.pgo", "b.pgo"} {
				cmd := exec.CommandContext(rt.Ctx, fakeGo, "tool", "pprof", "-top", "-flat",
					"-nodefraction=0", "-edgefraction=0", "-nodecount=2", prof)
				if _, err := cmd.Output(); err != nil {
					b.Fatal(err)
				}
			}
		}
	})

	b.Run("Parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := (&golang.OverlapCmd{
				Old:   "a.pgo",
				New:   "b.pgo",
				TopN:  2,
				GoCmd: fakeGo,
			}).Run(rt); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkPGOBench(b *testing.B) {
	dir := b.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o750); err != nil {
		b.Fatal(err)
	}
	fakeGo := filepath.Join(dir, "fake-go")
	testhelpers.WriteExec(b, fakeGo, `#!/bin/sh
sleep 0.02
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then
    printf '#!/bin/sh\necho "BenchmarkX 100 10 ns/op"\n' > "$arg"
    chmod 700 "$arg"
  fi
  prev="$arg"
done
`)
	fakeBenchstat := filepath.Join(dir, "fake-benchstat")
	testhelpers.WriteExec(b, fakeBenchstat, "#!/bin/sh\nsleep 0.02\necho 'sec/op: 10ns'\n")
	rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}

	run := func(b *testing.B, name string) {
		outDir := filepath.Join(dir, name)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if err := (&golang.BenchCmd{
				OutDir:    outDir,
				Variants:  []string{"off=off", "new=cand.pgo"},
				Packages:  []string{".", "./pkg"},
				Dir:       dir,
				Count:     1,
				BenchTime: "1ms",
				GoCmd:     fakeGo,
				Benchstat: fakeBenchstat,
			}).Run(rt); err != nil {
				b.Fatal(err)
			}
		}
	}

	b.Run("Sequential", func(b *testing.B) {
		prev := goruntime.GOMAXPROCS(1)
		defer goruntime.GOMAXPROCS(prev)
		run(b, "seq")
	})

	b.Run("Parallel", func(b *testing.B) {
		run(b, "par")
	})
}
