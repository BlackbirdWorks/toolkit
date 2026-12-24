// Package gha provides helpers for GitHub Actions outputs, environment files,
// step summaries, and workflow command annotations.
package gha

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
)

// LookupFunc looks up an environment variable by key.
type LookupFunc func(string) (string, bool)

// Lookup returns the value of key using fn, or "" when fn is nil or unset.
func Lookup(fn LookupFunc, key string) string {
	if fn == nil {
		return ""
	}
	v, _ := fn(key)
	return v
}

// OutputPath returns the GITHUB_OUTPUT path from lookup, or "".
func OutputPath(lookup LookupFunc) string {
	return Lookup(lookup, "GITHUB_OUTPUT")
}

// EnvPath returns the GITHUB_ENV path from lookup, or "".
func EnvPath(lookup LookupFunc) string {
	return Lookup(lookup, "GITHUB_ENV")
}

// SummaryPath returns the GITHUB_STEP_SUMMARY path from lookup, or "".
func SummaryPath(lookup LookupFunc) string {
	return Lookup(lookup, "GITHUB_STEP_SUMMARY")
}

// PathFile returns the GITHUB_PATH path from lookup, or "".
func PathFile(lookup LookupFunc) string {
	return Lookup(lookup, "GITHUB_PATH")
}

// WritePath appends dir to the GitHub Actions GITHUB_PATH file.
// If path is empty or dir is empty, it is a no-op.
func WritePath(path, dir string) error {
	if path == "" || dir == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open path file %s: %w", path, err)
	}
	defer f.Close()
	_, err = fmt.Fprintf(f, "%s\n", dir)
	return err
}

// WriteOutput appends a single key=value pair to the GitHub Actions output file
// at path. If path is empty, it is a no-op. Multiline values use a random
// heredoc delimiter so content cannot terminate the block early.
func WriteOutput(path, key, value string) error {
	if path == "" {
		return nil
	}
	return writeKV(path, key, value)
}

// WriteOutputs appends key=value pairs in sorted key order to path.
// If path is empty or kv is empty, it is a no-op.
func WriteOutputs(path string, kv map[string]string) error {
	if path == "" || len(kv) == 0 {
		return nil
	}
	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open output file %s: %w", path, err)
	}
	defer f.Close()

	for _, k := range keys {
		if err := formatKV(f, k, kv[k]); err != nil {
			return fmt.Errorf("write output %s: %w", k, err)
		}
	}
	return nil
}

// WriteEnv appends a key=value pair to the GitHub Actions environment file.
// If path is empty, it is a no-op.
func WriteEnv(path, key, value string) error {
	if path == "" {
		return nil
	}
	return writeKV(path, key, value)
}

// AppendSummary appends markdown content to the GitHub Actions step summary file.
// If path is empty, it is a no-op.
func AppendSummary(path, markdown string) error {
	if path == "" || markdown == "" {
		return nil
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open summary file %s: %w", path, err)
	}
	defer f.Close()

	if !strings.HasSuffix(markdown, "\n") {
		markdown += "\n"
	}
	if _, err := io.WriteString(f, markdown); err != nil {
		return fmt.Errorf("write summary file %s: %w", path, err)
	}
	return nil
}

// ErrorAnnotation writes a GitHub Actions ::error annotation to w.
// When file is non-empty it is included as a file property.
func ErrorAnnotation(w io.Writer, file, msg string) {
	writeAnnotation(w, "error", file, msg)
}

// WarningAnnotation writes a GitHub Actions ::warning annotation to w.
func WarningAnnotation(w io.Writer, msg string) {
	writeAnnotation(w, "warning", "", msg)
}

// NoticeAnnotation writes a GitHub Actions ::notice annotation to w.
func NoticeAnnotation(w io.Writer, msg string) {
	writeAnnotation(w, "notice", "", msg)
}

func writeAnnotation(w io.Writer, level, file, msg string) {
	if w == nil {
		return
	}
	escapedMsg := escapeData(msg)
	if file != "" {
		_, _ = fmt.Fprintf(w, "::%s file=%s::%s\n", level, escapeProperty(file), escapedMsg)
		return
	}
	_, _ = fmt.Fprintf(w, "::%s::%s\n", level, escapedMsg)
}

func escapeData(s string) string {
	r := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A")
	return r.Replace(s)
}

func escapeProperty(s string) string {
	r := strings.NewReplacer("%", "%25", "\r", "%0D", "\n", "%0A", ":", "%3A", ",", "%2C")
	return r.Replace(s)
}

func writeKV(path, key, value string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close()
	return formatKV(f, key, value)
}

func formatKV(w io.Writer, key, value string) error {
	if !strings.ContainsAny(value, "\n\r") {
		_, err := fmt.Fprintf(w, "%s=%s\n", key, value)
		return err
	}
	delim, err := randomDelimiter(value)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "%s<<%s\n%s\n%s\n", key, delim, value, delim)
	return err
}

func randomDelimiter(value string) (string, error) {
	var buf [12]byte
	for range 8 {
		if _, err := rand.Read(buf[:]); err != nil {
			return "", fmt.Errorf("generate delimiter: %w", err)
		}
		delim := "EOF_" + hex.EncodeToString(buf[:])
		if !strings.Contains(value, delim) {
			return delim, nil
		}
	}
	return "", fmt.Errorf("failed to generate unique heredoc delimiter")
}
