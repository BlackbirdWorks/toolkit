package coverage

import (
	"bufio"
	"encoding/xml"
	"fmt"
	"io"
	"math"
	"path"
	"sort"
)

type coberturaXML struct {
	XMLName         xml.Name           `xml:"coverage"`
	LineRate        string             `xml:"line-rate,attr"`
	BranchRate      string             `xml:"branch-rate,attr"`
	LinesCovered    int                `xml:"lines-covered,attr"`
	LinesValid      int                `xml:"lines-valid,attr"`
	BranchesCovered int                `xml:"branches-covered,attr"`
	BranchesValid   int                `xml:"branches-valid,attr"`
	Complexity      string             `xml:"complexity,attr"`
	Version         string             `xml:"version,attr"`
	Timestamp       string             `xml:"timestamp,attr"`
	Sources         []string           `xml:"sources>source"`
	Packages        []coberturaPackage `xml:"packages>package"`
}

type coberturaPackage struct {
	Name       string           `xml:"name,attr"`
	LineRate   string           `xml:"line-rate,attr"`
	BranchRate string           `xml:"branch-rate,attr"`
	Complexity string           `xml:"complexity,attr"`
	Classes    []coberturaClass `xml:"classes>class"`
}

type coberturaClass struct {
	Name       string          `xml:"name,attr"`
	Filename   string          `xml:"filename,attr"`
	LineRate   string          `xml:"line-rate,attr"`
	BranchRate string          `xml:"branch-rate,attr"`
	Complexity string          `xml:"complexity,attr"`
	Methods    struct{}        `xml:"methods"`
	Lines      []coberturaLine `xml:"lines>line"`
}

type coberturaLine struct {
	Number int    `xml:"number,attr"`
	Hits   int64  `xml:"hits,attr"`
	Branch string `xml:"branch,attr"`
}

// WriteCobertura writes a Cobertura 04 DTD XML report for the collected file stats.
func WriteCobertura(w io.Writer, stats map[string]*fileStat, linesCovered, linesTotal int) error {
	byPkg := make(map[string][]string)
	for file := range stats {
		pkg := path.Dir(file)
		if pkg == "" {
			pkg = "."
		}
		byPkg[pkg] = append(byPkg[pkg], file)
	}
	pkgNames := make([]string, 0, len(byPkg))
	for pkg := range byPkg {
		pkgNames = append(pkgNames, pkg)
		sort.Strings(byPkg[pkg])
	}
	sort.Strings(pkgNames)

	doc := coberturaXML{
		LineRate:     formatRate(linesCovered, linesTotal),
		BranchRate:   "0",
		LinesCovered: linesCovered,
		LinesValid:   linesTotal,
		Complexity:   "0",
		Version:      "1",
		Timestamp:    "0",
		Sources:      []string{"."},
		Packages:     make([]coberturaPackage, 0, len(pkgNames)),
	}

	for _, pkg := range pkgNames {
		files := byPkg[pkg]
		pkgTotal, pkgCovered := 0, 0
		classes := make([]coberturaClass, 0, len(files))
		for _, file := range files {
			fs := stats[file]
			lineNums := make([]int, 0, len(fs.hits))
			fileCovered := 0
			for ln, hits := range fs.hits {
				lineNums = append(lineNums, ln)
				if hits > 0 {
					fileCovered++
				}
			}
			sort.Ints(lineNums)
			pkgTotal += len(lineNums)
			pkgCovered += fileCovered

			lines := make([]coberturaLine, 0, len(lineNums))
			for _, ln := range lineNums {
				hits := fs.hits[ln]
				if hits > math.MaxInt32 {
					hits = math.MaxInt32
				}
				lines = append(lines, coberturaLine{
					Number: ln,
					Hits:   hits,
					Branch: "false",
				})
			}

			classes = append(classes, coberturaClass{
				Name:       file,
				Filename:   file,
				LineRate:   formatRate(fileCovered, len(lineNums)),
				BranchRate: "0",
				Complexity: "0",
				Lines:      lines,
			})
		}

		doc.Packages = append(doc.Packages, coberturaPackage{
			Name:       pkg,
			LineRate:   formatRate(pkgCovered, pkgTotal),
			BranchRate: "0",
			Complexity: "0",
			Classes:    classes,
		})
	}

	bw := bufio.NewWriter(w)
	if _, err := bw.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n"); err != nil {
		return err
	}
	if _, err := bw.WriteString(`<!DOCTYPE coverage SYSTEM "http://cobertura.sourceforge.net/xml/coverage-04.dtd">` + "\n"); err != nil {
		return err
	}
	enc := xml.NewEncoder(bw)
	enc.Indent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return fmt.Errorf("encode cobertura xml: %w", err)
	}
	if err := bw.WriteByte('\n'); err != nil {
		return err
	}
	return bw.Flush()
}

func formatRate(covered, total int) string {
	if total == 0 {
		return "1.000000"
	}
	return fmt.Sprintf("%.6f", float64(covered)/float64(total))
}
