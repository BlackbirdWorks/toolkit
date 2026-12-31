package golden

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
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
