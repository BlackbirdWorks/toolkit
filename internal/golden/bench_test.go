package golden

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"testing"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func BenchmarkManifestMatch(b *testing.B) {
	root := b.TempDir()
	recDir := filepath.Join(root, "recorders")
	if err := os.MkdirAll(recDir, 0o750); err != nil {
		b.Fatal(err)
	}
	entries := make([]entry, 0, 40)
	files := make([]string, 0, 320)
	for i := range 40 {
		rec := fmt.Sprintf("rec%d.go", i)
		if err := os.WriteFile(filepath.Join(recDir, rec), []byte("package r\n"), 0o600); err != nil {
			b.Fatal(err)
		}
		entries = append(entries, entry{
			Path:     fmt.Sprintf("fixtures/g%02d/*.json", i),
			Recorder: rec,
		})
		for j := range 8 {
			files = append(files, fmt.Sprintf("fixtures/g%02d/case%d.json", i, j))
		}
	}
	cfg := config{Manifest: "manifest.yaml", Recorders: "recorders"}
	m := manifest{Entries: entries}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out := report{Problems: []problem{}}
		rec := match(root, cfg, m, files, &out)
		if len(rec) != len(files) || len(out.Problems) != 0 {
			b.Fatalf("unexpected match: rec=%d problems=%d", len(rec), len(out.Problems))
		}
	}
}

func BenchmarkGoldenCopy(b *testing.B) {
	src := b.TempDir()
	runGit := func(args ...string) {
		cmd := exec.CommandContext(context.Background(), "git", args...)
		cmd.Dir = src
		if out, err := cmd.CombinedOutput(); err != nil {
			b.Fatalf("git %v: %v: %s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("config", "user.name", "Bench")
	runGit("config", "user.email", "bench@example.com")

	rawTok := base64.StdEncoding.EncodeToString([]byte("sample_token_value"))
	tokBytes, err := base64.StdEncoding.DecodeString(rawTok)
	if err != nil {
		b.Fatal(err)
	}
	payload := strings.Repeat("key: "+string(tokBytes)+"\n", 64)

	var cfg strings.Builder
	cfg.WriteString(
		"repository: example/source\nsourceSubdir: suites\ntargetDir: copied\nmanifest: copied/SOURCE.json\n",
	)
	cfg.WriteString("replacements:\n  - findBase64: " + rawTok + "\n    replace: __PLACEHOLDER__\nfiles:\n")
	for i := range 32 {
		rel := fmt.Sprintf("f%02d.yaml", i)
		full := filepath.Join(src, "suites", rel)
		if mkErr := os.MkdirAll(filepath.Dir(full), 0o750); mkErr != nil {
			b.Fatal(mkErr)
		}
		if wErr := os.WriteFile(full, []byte(payload), 0o600); wErr != nil {
			b.Fatal(wErr)
		}
		fmt.Fprintf(&cfg, "  - from: %s\n", rel)
	}
	runGit("add", ".")
	runGit("commit", "-m", "bench")

	dst := b.TempDir()
	cfgPath := filepath.Join(dst, "copy.yaml")
	if wErr := os.WriteFile(cfgPath, []byte(cfg.String()), 0o600); wErr != nil {
		b.Fatal(wErr)
	}
	rt := &runtime.Runtime{Ctx: context.Background(), Stdin: &bytes.Buffer{}, Stdout: io.Discard, Stderr: io.Discard}

	// fill copies into dst so that a check does not depend on which benchmarks ran before it.
	fill := func(b *testing.B) {
		b.Helper()
		if cErr := (&CopyCmd{Config: cfgPath, Source: src, Root: dst}).Run(rt); cErr != nil {
			b.Fatal(cErr)
		}
	}

	b.Run("CopySequential", func(b *testing.B) {
		prev := goruntime.GOMAXPROCS(1)
		defer goruntime.GOMAXPROCS(prev)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if cErr := (&CopyCmd{Config: cfgPath, Source: src, Root: dst}).Run(rt); cErr != nil {
				b.Fatal(cErr)
			}
		}
	})

	b.Run("CopyParallel", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if cErr := (&CopyCmd{Config: cfgPath, Source: src, Root: dst}).Run(rt); cErr != nil {
				b.Fatal(cErr)
			}
		}
	})

	b.Run("CheckSequential", func(b *testing.B) {
		prev := goruntime.GOMAXPROCS(1)
		defer goruntime.GOMAXPROCS(prev)
		fill(b)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if cErr := (&CopyCmd{Config: cfgPath, Source: src, Root: dst, Check: true}).Run(rt); cErr != nil {
				b.Fatal(cErr)
			}
		}
	})

	b.Run("CheckParallel", func(b *testing.B) {
		fill(b)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if cErr := (&CopyCmd{Config: cfgPath, Source: src, Root: dst, Check: true}).Run(rt); cErr != nil {
				b.Fatal(cErr)
			}
		}
	})
}
