package shard_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func writeFile(t *testing.T, root, rel, content string) string {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o600))
	return p
}

func makeRT(outPath string) (*runtime.Runtime, *bytes.Buffer, *bytes.Buffer) {
	var stdout, stderr bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &stderr,
		LookupEnv: func(k string) (string, bool) {
			if k == "GITHUB_OUTPUT" {
				return outPath, outPath != ""
			}
			return "", false
		},
	}
	return rt, &stdout, &stderr
}

func setupModule(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/demo\n\ngo 1.24\n")
	writeFile(t, dir, "cmd/app/main.go", "package main\nfunc main() {}\n")
	writeFile(t, dir, "cmd/app/main_test.go", "package main\nimport \"testing\"\nfunc TestMain(m *testing.M) {}\nfunc TestApp(t *testing.T) {}\n")
	writeFile(t, dir, "pkg/a/a.go", "package a\nfunc A() {}\n"+strings.Repeat("// line\n", 40))
	writeFile(t, dir, "pkg/b/b.go", "package b\nfunc B() {}\n")
	writeFile(t, dir, "pkg/c/c.go", "package c\nfunc C() {}\n")
	writeFile(t, dir, "pkg/c/int_test.go", "//go:build docker\n\npackage c\nimport \"testing\"\nfunc TestStoreInt(t *testing.T) {}\n")
	writeFile(t, dir, "pkg/d/e2e_test.go", "//go:build docker\n\npackage d\nimport \"testing\"\nfunc TestFlowE2E(t *testing.T) {}\n")
	writeFile(t, dir, "pkg/d/d.go", "package d\nfunc D() {}\n")
	assert.DirExists(t, dir)
	return dir
}
