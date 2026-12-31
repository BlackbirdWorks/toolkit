package check_test

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blackbirdworks/toolkit/internal/check"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func makeSampleGoSum(lines int) []byte {
	var sb strings.Builder
	for i := range lines {
		fmt.Fprintf(
			&sb,
			"github.com/example/mod%d v1.%d.%d h1:g61tztE5qeGQ89tm6NTjjM9VPIm088od1l6aSorWRWg=\n",
			i%200, i%20, i%10,
		)
	}
	return []byte(sb.String())
}

func BenchmarkGoSumFile(b *testing.B) {
	p := filepath.Join(b.TempDir(), "go.sum")
	if err := os.WriteFile(p, makeSampleGoSum(2000), 0o600); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		bad, err := check.GoSumFile(p)
		if err != nil || len(bad) != 0 {
			b.Fatalf("unexpected result: bad=%v err=%v", bad, err)
		}
	}
}

func BenchmarkGoSumDir(b *testing.B) {
	dir := b.TempDir()
	data := makeSampleGoSum(1500)
	for i := range 8 {
		sub := filepath.Join(dir, fmt.Sprintf("mod%d", i))
		if err := os.MkdirAll(sub, 0o750); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, "go.sum"), data, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdout: io.Discard,
		Stderr: io.Discard,
	}
	cmd := &check.GoSumCmd{Dir: dir}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := cmd.Run(rt); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkActionPins(b *testing.B) {
	dir := b.TempDir()
	wfDir := filepath.Join(dir, ".github", "workflows")
	if err := os.MkdirAll(wfDir, 0o750); err != nil {
		b.Fatal(err)
	}
	sha := strings.Repeat("a1b2c3d4", 5)
	var wf strings.Builder
	wf.WriteString("name: ci\non: push\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n")
	for i := range 20 {
		fmt.Fprintf(&wf, "      - name: step-%d\n        uses: actions/checkout@%s\n", i, sha)
	}
	data := []byte(wf.String())
	for i := range 12 {
		p := filepath.Join(wfDir, fmt.Sprintf("wf-%d.yml", i))
		if err := os.WriteFile(p, data, 0o600); err != nil {
			b.Fatal(err)
		}
	}
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdout: io.Discard,
		Stderr: io.Discard,
	}
	cmd := &check.ActionPinsCmd{Paths: []string{wfDir}, Length: 40}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := cmd.Run(rt); err != nil {
			b.Fatal(err)
		}
	}
}
