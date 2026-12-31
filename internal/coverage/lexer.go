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

// lineSet is the set of code lines of one file. Lines within the length of the file are flags in
// dense. A //line directive can number lines far beyond it; those are kept in far, so that memory
// follows the size of the file and not the line numbers it claims.
type lineSet struct {
	dense []bool
	far   map[int]struct{}
	last  int
}

func (s *lineSet) add(ln int) {
	s.last = max(s.last, ln)
	if ln < len(s.dense) {
		s.dense[ln] = true
		return
	}
	if s.far == nil {
		s.far = make(map[int]struct{})
	}
	s.far[ln] = struct{}{}
}

func (s *lineSet) has(ln int) bool {
	if ln < len(s.dense) {
		return s.dense[ln]
	}
	_, ok := s.far[ln]
	return ok
}

// CodeLines returns the 1-based line numbers in path that hold Go code
// (neither blank nor comment-only). It uses Go's stdlib go/scanner so
// comments, strings, runes, and multiline raw strings follow exact Go syntax.
func CodeLines(path string) (map[int]struct{}, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	code := scanCodeLinesBytes(path, src)
	count := len(code.far)
	for _, ok := range code.dense {
		if ok {
			count++
		}
	}
	lines := make(map[int]struct{}, count)
	for ln, ok := range code.dense {
		if ok {
			lines[ln] = struct{}{}
		}
	}
	for ln := range code.far {
		lines[ln] = struct{}{}
	}
	return lines, nil
}

// scanGoFile reads path once, optionally checks for a generated-file header in memory,
// and returns the set of its executable/code lines, numbered from 1.
func scanGoFile(path string, checkGenerated bool) (lineSet, bool, error) {
	src, err := os.ReadFile(path)
	if err != nil {
		return lineSet{}, false, err
	}
	isGen := false
	if checkGenerated {
		isGen, err = isGeneratedBytes(path, src)
		if err != nil {
			return lineSet{}, false, err
		}
	}
	return scanCodeLinesBytes(path, src), isGen, nil
}

func scanCodeLinesBytes(path string, src []byte) lineSet {
	fset := token.NewFileSet()
	file := fset.AddFile(path, fset.Base(), len(src))

	var s scanner.Scanner
	s.Init(file, src, nil, 0)

	lines := lineSet{dense: make([]bool, bytes.Count(src, []byte{'\n'})+2)}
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
		lines.add(startLine)
		if tok == token.STRING && strings.HasPrefix(lit, "`") {
			endLine := startLine + strings.Count(lit, "\n")
			for ln := startLine + 1; ln <= endLine; ln++ {
				lines.add(ln)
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
