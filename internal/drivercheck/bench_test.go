package drivercheck_test

import (
	"context"
	"io"
	"testing"
	"time"

	"github.com/blackbirdworks/toolkit/internal/drivercheck"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func benchDriverCheck(b *testing.B, sequential bool) {
	b.Helper()
	provs := []drivercheck.ProviderInfo{
		{
			Kind:        "ofrep",
			SDK:         "s1",
			Version:     "1.0.0",
			OpenFeature: drivercheck.LibraryInfo{SDK: "of", Version: "1.0.0"},
		},
		{
			Kind:        "goff",
			SDK:         "s2",
			Version:     "1.0.0",
			OpenFeature: drivercheck.LibraryInfo{SDK: "of", Version: "1.0.0"},
		},
		{
			Kind:        "ofrep-server",
			SDK:         "s3",
			Version:     "1.0.0",
			OpenFeature: drivercheck.LibraryInfo{SDK: "of", Version: "1.0.0"},
		},
		{
			Kind:        "goff-contrib",
			SDK:         "s4",
			Version:     "1.0.0",
			OpenFeature: drivercheck.LibraryInfo{SDK: "of", Version: "1.0.0"},
		},
	}
	srv := newStubDriver("go", provs)
	defer srv.Close()

	rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}
	cmd := &drivercheck.Cmd{
		BaseURL:      srv.URL,
		SkipVersions: true,
		Sequential:   sequential,
		LongPollMs:   50,
		EventTimeout: 5 * time.Second,
		FlipDelay:    10 * time.Millisecond,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := cmd.Run(rt); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDriverCheckConcurrent(b *testing.B) {
	benchDriverCheck(b, false)
}

func BenchmarkDriverCheckSequential(b *testing.B) {
	benchDriverCheck(b, true)
}
