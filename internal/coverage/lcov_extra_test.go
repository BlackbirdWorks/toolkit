package coverage_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/coverage"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

func TestLCOVReport_ExtraPaths(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	mainInfo := filepath.Join(dir, "main.info")
	baseInfo := filepath.Join(dir, "base.info")
	hdrFile := filepath.Join(dir, "header.md")
	cfgFile := filepath.Join(dir, "cov.yml")
	summaryFile := filepath.Join(dir, "summary.md")
	stepSumFile := filepath.Join(dir, "step.md")
	mergedFile := filepath.Join(dir, "merged.info")
	outFile := filepath.Join(dir, "gh.out")

	require.NoError(t, os.WriteFile(mainInfo, []byte(
		"SF:crates/a/src/lib.rs\nDA:1,1\nDA:2,0\nend_of_record\n"+
			"SF:crates/b/src/main.rs\nDA:1,1\nDA:2,1\nend_of_record\n"+
			"SF:gen/skip.rs\nDA:1,0\nend_of_record\n",
	), 0o600))
	require.NoError(t, os.WriteFile(baseInfo, []byte(
		"SF:crates/a/src/lib.rs\nDA:1,1\nDA:2,1\nend_of_record\n",
	), 0o600))
	require.NoError(t, os.WriteFile(hdrFile, []byte("Header line"), 0o600))
	require.NoError(t, os.WriteFile(cfgFile, []byte("threshold:\n  total: 90\n  package: 80\n  file: 70\nexclude:\n  paths:\n    - 'gen/'\n"), 0o600))

	var stdout, stderr bytes.Buffer
	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdin:  &bytes.Buffer{},
		Stdout: &stdout,
		Stderr: &stderr,
		LookupEnv: func(k string) (string, bool) {
			switch k {
			case "GITHUB_OUTPUT":
				return outFile, true
			case "GITHUB_STEP_SUMMARY":
				return stepSumFile, true
			default:
				return "", false
			}
		},
	}

	filesUnder := 80.0
	err := (&coverage.ReportCmd{
		Profiles:         []string{mainInfo},
		Format:           "lcov",
		Root:             dir,
		Title:            "### Rust Coverage",
		HeaderFile:       hdrFile,
		Compare:          []string{"Base=" + baseInfo},
		Exclude:          []string{"gen/"},
		ShowExcluded:     true,
		GroupDepth:       2,
		FilesUnder:       &filesUnder,
		Summary:          summaryFile,
		WriteStepSummary: true,
		Merged:           mergedFile,
		Config:           cfgFile,
	}).Run(rt)
	require.Error(t, err)
	md := stdout.String()
	assert.Contains(t, md, "Header line")
	assert.Contains(t, md, "### Rust Coverage")
	assert.Contains(t, md, "Base")
	assert.Contains(t, md, "(not in the total)")
	assert.Contains(t, md, "crates/a/src/lib.rs")
	_, sErr := os.Stat(summaryFile)
	assert.NoError(t, sErr)
	_, sErr = os.Stat(stepSumFile)
	assert.NoError(t, sErr)
	_, sErr = os.Stat(mergedFile)
	assert.NoError(t, sErr)
	ghOut, rErr := os.ReadFile(outFile)
	require.NoError(t, rErr)
	assert.Contains(t, string(ghOut), "passed=false")

	t.Run("invalid compare and missing header file", func(t *testing.T) {
		t.Parallel()
		rt2 := &runtime.Runtime{
			Ctx:       context.Background(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &bytes.Buffer{},
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(string) (string, bool) { return "", false },
		}
		require.ErrorContains(t, (&coverage.ReportCmd{
			Profiles: []string{mainInfo},
			Format:   "lcov",
			Root:     dir,
			Compare:  []string{"bad-spec"},
		}).Run(rt2), "invalid --compare")

		require.ErrorContains(t, (&coverage.ReportCmd{
			Profiles:   []string{mainInfo},
			Format:     "lcov",
			Root:       dir,
			HeaderFile: filepath.Join(dir, "nope.md"),
		}).Run(rt2), "read --header-file")
	})

	t.Run("include filter and group depth zero", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		rt3 := &runtime.Runtime{
			Ctx:       context.Background(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &out,
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(string) (string, bool) { return "", false },
		}
		err := (&coverage.ReportCmd{
			Profiles:   []string{mainInfo},
			Format:     "lcov",
			Root:       dir,
			Include:    []string{"crates/b/**"},
			GroupDepth: 0,
		}).Run(rt3)
		require.NoError(t, err)
		assert.Contains(t, out.String(), "crates/b/src")
		assert.Contains(t, out.String(), "100.0%")
	})

	t.Run("expand dir info files, merge stdout, format detection, and threshold config errors", func(t *testing.T) {
		t.Parallel()
		sub := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(sub, "one.info"), []byte("SF:src/a.rs\nDA:1,1\nDA:2,0\nend_of_record\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(sub, "two.info"), []byte("SF:src/a.rs\nDA:2,3\nend_of_record\n"), 0o600))
		paths, eErr := coverage.ExpandProfilesWithFormat([]string{sub}, "lcov")
		require.NoError(t, eErr)
		assert.Len(t, paths, 2)

		fmtGot, dErr := coverage.DetectFormat("auto", paths)
		require.NoError(t, dErr)
		assert.Equal(t, "lcov", fmtGot)
		fmtGot, dErr = coverage.DetectFormat("auto", []string{filepath.Join(sub, "missing.info")})
		require.NoError(t, dErr)
		assert.Equal(t, "go", fmtGot)
		_, dErr = coverage.DetectFormat("bogus", paths)
		require.ErrorContains(t, dErr, "unknown coverage format")
		_, eErr = coverage.ExpandProfilesWithFormat([]string{filepath.Join(sub, "missing*.info")}, "lcov")
		require.Error(t, eErr)

		var mOut bytes.Buffer
		rt4 := &runtime.Runtime{
			Ctx:       context.Background(),
			Stdin:     &bytes.Buffer{},
			Stdout:    &mOut,
			Stderr:    &bytes.Buffer{},
			LookupEnv: func(string) (string, bool) { return "", false },
		}
		require.NoError(t, (&coverage.MergeCmd{Profiles: []string{sub}, Format: "lcov"}).Run(rt4))
		assert.Contains(t, mOut.String(), "DA:2,3")

		_, pErr := coverage.ParseThresholdConfigFile(filepath.Join(sub, "missing.yml"))
		require.ErrorContains(t, pErr, "read coverage config")
		badCfg := filepath.Join(sub, "bad.yml")
		require.NoError(t, os.WriteFile(badCfg, []byte("threshold: [broken"), 0o600))
		_, pErr = coverage.ParseThresholdConfigFile(badCfg)
		require.ErrorContains(t, pErr, "parse coverage config")

		require.Error(t, (&coverage.ReportCmd{
			Profiles: []string{mainInfo},
			Format:   "lcov",
			Root:     dir,
			FileMin:  []string{"bad=notnum"},
		}).Run(rt4))
		require.Error(t, (&coverage.ReportCmd{
			Profiles: []string{mainInfo},
			Format:   "lcov",
			Root:     dir,
			FileMin:  []string{"/=50"},
		}).Run(rt4))

		mergedOut := filepath.Join(sub, "out", "merged.info")
		require.NoError(t, (&coverage.MergeCmd{
			Profiles: []string{sub},
			Format:   "lcov",
			Output:   mergedOut,
		}).Run(rt4))
		mBytes, mErr := os.ReadFile(mergedOut)
		require.NoError(t, mErr)
		assert.Contains(t, string(mBytes), "SF:src/a.rs")

		// Unknown extension with SF: detection, empty/comment file with .info fallback, and explicit "go".
		extOnly := filepath.Join(sub, "extonly.info")
		require.NoError(t, os.WriteFile(extOnly, []byte("\n\n"), 0o600))
		f1, e1 := coverage.DetectFormat("auto", []string{extOnly})
		require.NoError(t, e1)
		assert.Equal(t, "lcov", f1)
		f2, e2 := coverage.DetectFormat("go", []string{extOnly})
		require.NoError(t, e2)
		assert.Equal(t, "go", f2)
		_, e3 := coverage.ExpandProfilesWithFormat(nil, "lcov")
		require.Error(t, e3)

		// Files-under with multiple files below threshold and with threshold 0 (none below).
		multiInfo := filepath.Join(sub, "multi.info")
		require.NoError(t, os.WriteFile(multiInfo, []byte(
			"SF:a.rs\nDA:1,0\nend_of_record\n"+
				"SF:b.rs\nDA:1,0\nend_of_record\n"+
				"SF:c.rs\nDA:1,1\nDA:2,0\nend_of_record\n",
		), 0o600))
		var outLow, outNone bytes.Buffer
		rtLow := &runtime.Runtime{Ctx: context.Background(), Stdin: &bytes.Buffer{}, Stdout: &outLow, Stderr: &bytes.Buffer{}, LookupEnv: func(string) (string, bool) { return "", false }}
		under90 := 90.0
		require.NoError(t, (&coverage.ReportCmd{Profiles: []string{multiInfo}, Format: "lcov", Root: sub, FilesUnder: &under90}).Run(rtLow))
		assert.Contains(t, outLow.String(), "a.rs")
		assert.Contains(t, outLow.String(), "b.rs")

		rtNone := &runtime.Runtime{Ctx: context.Background(), Stdin: &bytes.Buffer{}, Stdout: &outNone, Stderr: &bytes.Buffer{}, LookupEnv: func(string) (string, bool) { return "", false }}
		under0 := 0.0
		require.NoError(t, (&coverage.ReportCmd{Profiles: []string{multiInfo}, Format: "lcov", Root: sub, FilesUnder: &under0}).Run(rtNone))
		assert.Contains(t, outNone.String(), "None.")

		// Invalid DA record and missing compare file return errors.
		badInfo := filepath.Join(sub, "bad.info")
		require.NoError(t, os.WriteFile(badInfo, []byte("SF:x.rs\nDA:notanumber,1\nend_of_record\n"), 0o600))
		require.Error(t, (&coverage.ReportCmd{Profiles: []string{badInfo}, Format: "lcov", Root: sub}).Run(rtNone))
		require.Error(t, (&coverage.ReportCmd{Profiles: []string{multiInfo}, Format: "lcov", Root: sub, Compare: []string{"Old=" + filepath.Join(sub, "nope.info")}}).Run(rtNone))
		require.Error(t, (&coverage.ReportCmd{Profiles: []string{multiInfo}, Format: "lcov", Root: sub, Summary: sub}).Run(rtNone))
		require.Error(t, (&coverage.ReportCmd{Profiles: []string{multiInfo}, Format: "lcov", Root: sub, Merged: sub}).Run(rtNone))

		// Threshold config file override with file:, bad pattern, bad exclude mapping/sequence, and report config error.
		ovCfg := filepath.Join(sub, "ov.yml")
		require.NoError(t, os.WriteFile(ovCfg, []byte("threshold:\n  file: 50\noverride:\n  - file: a.rs\n    threshold: 90\n  - path: b.rs\n    threshold: 80\n"), 0o600))
		_, pErr = coverage.ParseThresholdConfigFile(ovCfg)
		require.NoError(t, pErr)
		for _, bad := range []string{
			"override:\n  - package: /\n    threshold: 50\n",
			"override:\n  - file: /\n    threshold: 50\n",
			"override:\n  - path: /\n    threshold: 50\n",
			"exclude:\n  paths: not-a-list\n",
			"exclude:\n  - paths: not-a-list\n",
		} {
			p := filepath.Join(sub, "b.yml")
			require.NoError(t, os.WriteFile(p, []byte(bad), 0o600))
			_, pErr = coverage.ParseThresholdConfigFile(p)
			require.Error(t, pErr)
		}

		// LCOV without end_of_record and with ignored record types (TN, FN, LF, LH, BRDA).
		noEOR := filepath.Join(sub, "noeor.info")
		require.NoError(t, os.WriteFile(noEOR, []byte("TN:\nSF:z.rs\nFN:1,f\nDA:1,2\nLF:1\nLH:1\nBRDA:1,0,0,1\n"), 0o600))
		require.NoError(t, (&coverage.ReportCmd{Profiles: []string{noEOR}, Format: "lcov", Root: sub, Exclude: []string{"/"}}).Run(rtNone))
		require.Error(t, (&coverage.ReportCmd{Profiles: []string{multiInfo}, Format: "lcov", Root: sub, Config: filepath.Join(sub, "missing.yml")}).Run(rtNone))
		require.Error(t, (&coverage.ReportCmd{Profiles: []string{multiInfo}, Format: "lcov", Root: sub, WriteStepSummary: true}).Run(&runtime.Runtime{
			Ctx: context.Background(), Stdin: &bytes.Buffer{}, Stdout: &outNone, Stderr: &bytes.Buffer{},
			LookupEnv: func(k string) (string, bool) {
				if k == "GITHUB_STEP_SUMMARY" {
					return sub, true
				}
				return "", false
			},
		}))
	})
}
