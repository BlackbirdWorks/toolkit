//go:build !windows

package golang_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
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
}

func BenchmarkPGOOverlap(b *testing.B) {
	dir := b.TempDir()
	fakeGo := filepath.Join(dir, "fake-go")
	testhelpers.WriteExec(b, fakeGo, `#!/bin/sh
printf '      flat  flat%%   sum%%        cum   cum%%\n'
printf '     10ms  50%%  50%%      10ms  50%%  pkg.A\n'
printf '     10ms  50%% 100%%      10ms 100%%  pkg.B\n'
`)
	rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}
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
}
