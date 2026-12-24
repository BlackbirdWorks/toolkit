package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// SplitShellArgs splits a command string into arguments honoring single quotes,
// double quotes, backslash escapes, and multi-line whitespace.
func SplitShellArgs(input string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inToken := false
	inSingle := false
	inDouble := false
	escaped := false

	flush := func() {
		if inToken {
			args = append(args, cur.String())
			cur.Reset()
			inToken = false
		}
	}

	for _, r := range input {
		if escaped {
			if inDouble && r != '"' && r != '\\' && r != '$' && r != '`' && r != '\n' {
				cur.WriteRune('\\')
			}
			if r != '\n' {
				cur.WriteRune(r)
				inToken = true
			}
			escaped = false
			continue
		}
		if inSingle {
			if r == '\'' {
				inSingle = false
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		if inDouble {
			switch r {
			case '"':
				inDouble = false
			case '\\':
				escaped = true
			default:
				cur.WriteRune(r)
			}
			continue
		}
		switch {
		case r == '\\':
			escaped = true
			inToken = true
		case r == '\'':
			inSingle = true
			inToken = true
		case r == '"':
			inDouble = true
			inToken = true
		case unicode.IsSpace(r):
			flush()
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}

	if escaped {
		return nil, errors.New("trailing backslash in arguments")
	}
	if inSingle {
		return nil, errors.New("unclosed single quote in arguments")
	}
	if inDouble {
		return nil, errors.New("unclosed double quote in arguments")
	}
	flush()
	return args, nil
}

// ParseJSONArgs parses a JSON array of string arguments.
func ParseJSONArgs(input string) ([]string, error) {
	var args []string
	if err := json.Unmarshal([]byte(input), &args); err != nil {
		return nil, fmt.Errorf("parse JSON args array: %w", err)
	}
	if args == nil {
		return nil, errors.New("JSON args must be an array of strings, not null")
	}
	return args, nil
}

// ParseLineArgs splits input into one argument per non-empty line without trimming leading/trailing spaces
// inside an argument beyond stripping trailing CR.
func ParseLineArgs(input string) []string {
	var args []string
	for _, line := range strings.Split(input, "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		args = append(args, line)
	}
	return args
}

func expandDispatchArgs(args []string) ([]string, bool, error) {
	if len(args) != 2 {
		return args, false, nil
	}
	switch args[0] {
	case "--run-args-shell":
		parsed, err := SplitShellArgs(args[1])
		return parsed, true, err
	case "--run-args-json":
		parsed, err := ParseJSONArgs(args[1])
		return parsed, true, err
	case "--run-args-lines":
		return ParseLineArgs(args[1]), true, nil
	default:
		return args, false, nil
	}
}
