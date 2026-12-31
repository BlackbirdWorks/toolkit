//go:build !windows

package secretscan_test

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/secretscan"
)

func BenchmarkSelftest(b *testing.B) {
	dir := b.TempDir()
	var cases strings.Builder
	cases.WriteString("requireRules: '^generic-'\nfound:\n")
	sampleVal := base64.StdEncoding.EncodeToString([]byte("plain-sample-value"))
	for i := range 24 {
		fmt.Fprintf(&cases, "  - name: s%02d\n    file: f%02d.txt\n    content: %s\n", i, i, sampleVal)
	}
	cases.WriteString("clean:\n  - name: clean1\n    file: ok.txt\n    content: b2sK\n")
	casesPath := filepath.Join(dir, "cases.yaml")
	if err := os.WriteFile(casesPath, []byte(cases.String()), 0o600); err != nil {
		b.Fatal(err)
	}

	gitleaksCfg := filepath.Join(dir, "gitleaks.toml")
	tomlText := "[[rules]]\nid = \"generic-one\"\nregex = \"plain\"\n"
	if err := os.WriteFile(gitleaksCfg, []byte(tomlText), 0o600); err != nil {
		b.Fatal(err)
	}

	fakeBin := filepath.Join(dir, "fake-gitleaks")
	script := `#!/bin/sh
dir="$2"
report=""
while [ $# -gt 0 ]; do
  if [ "$1" = "-r" ]; then report="$2"; shift 2; else shift; fi
done
sleep 0.02
case "$dir" in
  *clean) printf '[]' > "$report" ;;
  *)
    printf '[' > "$report"
    first=1
    for p in "$dir"/*/*; do
      if [ "$first" -eq 0 ]; then printf ',' >> "$report"; fi
      first=0
      printf '{"RuleID":"generic-one","File":"%s","StartLine":1}' "$p" >> "$report"
    done
    printf ']' >> "$report"
    ;;
esac
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o700); err != nil {
		b.Fatal(err)
	}

	cmd := &secretscan.Cmd{
		Config:         casesPath,
		GitleaksConfig: gitleaksCfg,
		Gitleaks:       fakeBin,
	}
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdout: io.Discard,
		Stderr: io.Discard,
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := cmd.Run(rt); err != nil {
			b.Fatal(err)
		}
	}
}
