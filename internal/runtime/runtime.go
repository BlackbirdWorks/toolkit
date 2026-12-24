// Package runtime defines shared CLI execution context and structured exit errors.
package runtime

import (
	"context"
	"errors"
	"io"

	"github.com/blackbirdworks/toolkit/internal/gha"
)

const (
	// ExitOK indicates success.
	ExitOK = 0
	// ExitFailure indicates a general error or failed check.
	ExitFailure = 1
	// ExitUsage indicates invalid CLI flags or arguments.
	ExitUsage = 2
)

// Runtime provides injectable process streams, environment lookup, and context
// for every CLI command.
type Runtime struct {
	Ctx       context.Context
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
	LookupEnv gha.LookupFunc
}

// OutputPath returns GITHUB_OUTPUT from LookupEnv.
func (r *Runtime) OutputPath() string {
	return gha.OutputPath(r.LookupEnv)
}

// EnvPath returns GITHUB_ENV from LookupEnv.
func (r *Runtime) EnvPath() string {
	return gha.EnvPath(r.LookupEnv)
}

// SummaryPath returns GITHUB_STEP_SUMMARY from LookupEnv.
func (r *Runtime) SummaryPath() string {
	return gha.SummaryPath(r.LookupEnv)
}

// PathFile returns GITHUB_PATH from LookupEnv.
func (r *Runtime) PathFile() string {
	return gha.PathFile(r.LookupEnv)
}

// ExitError carries an explicit process exit code.
type ExitError struct {
	Code    int
	Err     error
	Printed bool
}

// Error implements the error interface.
func (e *ExitError) Error() string {
	if e.Err != nil {
		return e.Err.Error()
	}
	return ""
}

// Unwrap returns the wrapped error.
func (e *ExitError) Unwrap() error {
	return e.Err
}

// ExitCodeOf extracts the process exit code from err.
func ExitCodeOf(err error) int {
	if err == nil {
		return ExitOK
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}
	return ExitFailure
}

// IsPrinted reports whether err has already printed its diagnostic output.
func IsPrinted(err error) bool {
	var exitErr *ExitError
	return errors.As(err, &exitErr) && exitErr.Printed
}
