package coverage

import (
	"bufio"
	"bytes"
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
	flags := scanCodeLinesBytes(path, src)
	count := 0
	for _, ok := range flags {
		if ok {
			count++
		}
	}
	lines := make(map[int]struct{}, count)
	for ln, ok := range flags {
		if ok {
			lines[ln] = struct{}{}
		}
	}
	return lines, nil
}

// scanGoFile reads path once, optionally checks for a generated-file header in memory,
// and returns a 1-indexed boolean slice marking executable/code lines.
func scanGoFile(path string, checkGenerated bool) ([]bool, bool, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, false, err
	}
	isGen := false
	if checkGenerated {
		isGen, err = isGeneratedBytes(path, src)
		if err != nil {
			return nil, false, err
		}
	}
	return scanCodeLinesBytes(path, src), isGen, nil
}

func scanCodeLinesBytes(path string, src []byte) []bool {
	fset := token.NewFileSet()
	file := fset.AddFile(path, fset.Base(), len(src))

	var s scanner.Scanner
	s.Init(file, src, nil, 0)

	lines := make([]bool, file.LineCount()+2)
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
		startLine := file.Line(pos)
		if startLine >= len(lines) {
			grown := make([]bool, startLine+1)
			copy(grown, lines)
			lines = grown
		}
		lines[startLine] = true
		if tok == token.STRING && strings.HasPrefix(lit, "`") {
			extraLines := strings.Count(lit, "\n")
			endLine := startLine + extraLines
			if endLine >= len(lines) {
				grown := make([]bool, endLine+1)
				copy(grown, lines)
				lines = grown
			}
			for ln := startLine + 1; ln <= endLine; ln++ {
				lines[ln] = true
			}
		}
	}
	return lines
}

// IsGenerated reports whether path carries a standard Go generated-file header.
// It uses stdlib go/parser + ast.IsGenerated and falls back to scanning the
// first 40 lines when the file cannot be parsed.
func IsGenerated(path string) (bool, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	return isGeneratedBytes(path, src)
}

func isGeneratedBytes(path string, src []byte) (bool, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, path, src, parser.PackageClauseOnly|parser.ParseComments)
	if err == nil {
		return ast.IsGenerated(file), nil
	}

	sc := bufio.NewScanner(bytes.NewReader(src))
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
