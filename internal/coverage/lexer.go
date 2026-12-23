package coverage

import (
	"bufio"
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"os"
	"regexp"
	"strings"
)

var generatedRe = regexp.MustCompile(`^// Code generated .* DO NOT EDIT\.?$`)

// CodeLines returns the 1-based line numbers in path that hold Go code
// (neither blank nor comment-only). It uses Go's stdlib go/scanner so
// comments, strings, runes, and multiline raw strings follow exact Go syntax.
func CodeLines(path string) (map[int]struct{}, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	fset := token.NewFileSet()
	file := fset.AddFile(path, fset.Base(), len(src))

	var s scanner.Scanner
	s.Init(file, src, nil, 0)

	lines := make(map[int]struct{})
	for {
		pos, tok, lit := s.Scan()
		if tok == token.EOF {
			break
		}
		if tok == token.COMMENT {
			continue
		}
		if tok == token.SEMICOLON && lit == "\n" {
			continue
		}
		startLine := fset.Position(pos).Line
		lines[startLine] = struct{}{}
		if tok == token.STRING && strings.HasPrefix(lit, "`") {
			extraLines := strings.Count(lit, "\n")
			for offset := 1; offset <= extraLines; offset++ {
				lines[startLine+offset] = struct{}{}
			}
		}
	}
	return lines, nil
}

// IsGenerated reports whether path carries a standard Go generated-file header.
// It uses stdlib go/parser + ast.IsGenerated and falls back to scanning the
// first 40 lines when the file cannot be parsed.
func IsGenerated(path string) (bool, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, nil, parser.PackageClauseOnly|parser.ParseComments)
	if err == nil {
		return ast.IsGenerated(file), nil
	}

	f, openErr := os.Open(path)
	if openErr != nil {
		return false, openErr
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for range 40 {
		if !sc.Scan() {
			break
		}
		if generatedRe.MatchString(strings.TrimSpace(sc.Text())) {
			return true, nil
		}
	}
	return false, sc.Err()
}
