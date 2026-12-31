package coverage

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func BenchmarkReadProfiles(b *testing.B) {
	dir := b.TempDir()
	paths := make([]string, 8)
	for f := range 8 {
		var sb strings.Builder
		sb.WriteString("mode: atomic\n")
		for i := range 400 {
			fmt.Fprintf(
				&sb,
				"github.com/example/repo/pkg%d/file%d.go:%d.1,%d.20 3 %d\n",
				f, i%20, i+1, i+2, i%5,
			)
		}
		p := filepath.Join(dir, fmt.Sprintf("p%d.out", f))
		if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
			b.Fatal(err)
		}
		paths[f] = p
	}
	mods := map[string]string{"github.com/example/repo": "."}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		bc, err := readProfiles(paths, mods, true)
		if err != nil {
			b.Fatal(err)
		}
		if err := writeMergedProfile(io.Discard, bc.mode, bc, false, nil); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkReadAndWriteLCOV(b *testing.B) {
	dir := b.TempDir()
	paths := make([]string, 8)
	for f := range 8 {
		var sb strings.Builder
		for s := range 10 {
			fmt.Fprintf(&sb, "SF:crates/c%d/src/f%d.rs\n", f, s)
			for ln := 1; ln <= 100; ln++ {
				fmt.Fprintf(&sb, "DA:%d,%d\n", ln, (ln+f)%4)
			}
			sb.WriteString("end_of_record\n")
		}
		p := filepath.Join(dir, fmt.Sprintf("c%d.info", f))
		if err := os.WriteFile(p, []byte(sb.String()), 0o600); err != nil {
			b.Fatal(err)
		}
		paths[f] = p
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		files, err := ReadLCOVFiles(paths)
		if err != nil {
			b.Fatal(err)
		}
		if err := WriteLCOV(io.Discard, files); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkToRepoPath(b *testing.B) {
	mods := map[string]string{
		"github.com/example/repo":             ".",
		"github.com/example/repo/modules/a":   "modules/a",
		"github.com/example/repo/modules/b":   "modules/b",
		"github.com/example/repo/modules/c/d": "modules/c/d",
	}
	target := "github.com/example/repo/modules/c/d/pkg/eval.go"
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, ok := ToRepoPath(target, mods); !ok {
			b.Fatal("expected match")
		}
	}
}
