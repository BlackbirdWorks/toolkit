package check

import (
	"encoding/json"
	"fmt"
	"io"
)

func readAllReader(r io.Reader) ([]byte, error) {
	return io.ReadAll(r)
}

// NormalizeSARIF deduplicates stacks inside each result and attaches a default location
// when a result has no locations (matching GitHub code scanning requirements).
func NormalizeSARIF(raw []byte, defaultURI string, defaultLine int) ([]byte, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse SARIF JSON: %w", err)
	}
	if defaultURI == "" {
		defaultURI = "go.mod"
	}
	if defaultLine < 1 {
		defaultLine = 1
	}

	runs, _ := doc["runs"].([]any)
	for _, rItem := range runs {
		run, ok := rItem.(map[string]any)
		if !ok {
			continue
		}
		results, _ := run["results"].([]any)
		for _, resItem := range results {
			res, ok := resItem.(map[string]any)
			if !ok {
				continue
			}
			if stacks, hasStacks := res["stacks"].([]any); hasStacks {
				seen := make(map[string]bool, len(stacks))
				deduped := make([]any, 0, len(stacks))
				for _, st := range stacks {
					keyBytes, mErr := json.Marshal(st)
					key := string(keyBytes)
					if mErr != nil || !seen[key] {
						seen[key] = true
						deduped = append(deduped, st)
					}
				}
				res["stacks"] = deduped
			}
			locs, _ := res["locations"].([]any)
			if len(locs) == 0 {
				res["locations"] = []any{
					map[string]any{
						"physicalLocation": map[string]any{
							"artifactLocation": map[string]any{"uri": defaultURI},
							"region":           map[string]any{"startLine": defaultLine},
						},
					},
				}
			}
		}
	}

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}
