package golang_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/blackbirdworks/toolkit/internal/golang"
	"github.com/blackbirdworks/toolkit/internal/runtime"
	"github.com/blackbirdworks/toolkit/internal/testhelpers"
)

func TestPGOValidateBoundsAndSamples(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	prof := filepath.Join(dir, "cand.pgo")
	require.NoError(t, os.WriteFile(prof, bytes.Repeat([]byte("a"), 500), 0o600))
	link := filepath.Join(dir, "link.pgo")
	require.NoError(t, os.Symlink(prof, link))

	fakeGoOK := filepath.Join(dir, "go-ok")
	testhelpers.WriteExec(t, fakeGoOK, "#!/bin/sh\necho 'Showing nodes accounting for 1.2s, 100% of 1.2s total'\n")
	fakeGoEmpty := filepath.Join(dir, "go-empty")
	testhelpers.WriteExec(t, fakeGoEmpty, "#!/bin/sh\necho 'no samples here'\n")

	tests := []struct {
		name    string
		cmd     golang.ValidateCmd
		wantErr string
	}{
		{
			name: "valid bounded profile with samples",
			cmd: golang.ValidateCmd{
				Profile:        prof,
				GoCmd:          fakeGoOK,
				MinBytes:       100,
				MaxBytes:       1000,
				RequireSamples: true,
			},
		},
		{
			name:    "rejects symlink",
			cmd:     golang.ValidateCmd{Profile: link, GoCmd: fakeGoOK},
			wantErr: "empty or a directory",
		},
		{
			name:    "below min bytes",
			cmd:     golang.ValidateCmd{Profile: prof, GoCmd: fakeGoOK, MinBytes: 600},
			wantErr: "below minimum",
		},
		{
			name:    "above max bytes",
			cmd:     golang.ValidateCmd{Profile: prof, GoCmd: fakeGoOK, MaxBytes: 400},
			wantErr: "above maximum",
		},
		{
			name:    "no samples reported",
			cmd:     golang.ValidateCmd{Profile: prof, GoCmd: fakeGoEmpty, RequireSamples: true},
			wantErr: "has no samples",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt, _ := makeRT("")
			err := tc.cmd.Run(rt)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestPGOCheckAndOverlap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	fakeGoCheck := filepath.Join(dir, "go-check")
	testhelpers.WriteExec(t, fakeGoCheck, `#!/bin/sh
case "$3" in
  *with-pgo) printf '\tbuild\t-pgo=/repo/cmd/relayproxy/default.pgo\n' ;;
  *other-pgo) printf '\tbuild\t-pgo=/repo/other.pgo\n' ;;
  *no-pgo) printf '\tbuild\t-trimpath=true\n' ;;
  *) exit 1 ;;
esac
`)

	t.Run("check accepts matching suffix and rejects wrong/missing pgo", func(t *testing.T) {
		t.Parallel()
		rt, stdout := makeRT("")
		require.NoError(t, (&golang.CheckCmd{
			Binary:       "with-pgo",
			ExpectSuffix: "/cmd/relayproxy/default.pgo",
			GoCmd:        fakeGoCheck,
		}).Run(rt))
		assert.Contains(t, stdout.String(), "-pgo=/repo/cmd/relayproxy/default.pgo")

		rt2, _ := makeRT("")
		require.ErrorContains(t, (&golang.CheckCmd{
			Binary:       "other-pgo",
			ExpectSuffix: "/cmd/relayproxy/default.pgo",
			GoCmd:        fakeGoCheck,
		}).Run(rt2), "expected suffix")

		rt3, _ := makeRT("")
		require.ErrorContains(t, (&golang.CheckCmd{
			Binary: "no-pgo",
			GoCmd:  fakeGoCheck,
		}).Run(rt3), "not built with a -pgo= profile")
	})

	fakeGoOverlap := filepath.Join(dir, "go-overlap")
	testhelpers.WriteExec(t, fakeGoOverlap, `#!/bin/sh
printf '      flat  flat%%   sum%%        cum   cum%%\n'
for last do true; done
case "$last" in
  *old.pgo)
    printf '     10ms  50%%  50%%      10ms  50%%  pkg.A\n'
    printf '     10ms  50%% 100%%      10ms 100%%  pkg.B\n'
    ;;
  *new.pgo)
    printf '     10ms  50%%  50%%      10ms  50%%  pkg.B\n'
    printf '     10ms  50%% 100%%      10ms 100%%  pkg.C\n'
    ;;
  *short.pgo)
    printf '     10ms 100%% 100%%      10ms 100%%  pkg.A\n'
    ;;
esac
`)

	t.Run("overlap computes intersection concurrently in text and json", func(t *testing.T) {
		t.Parallel()
		rt, stdout := makeRT("")
		require.NoError(t, (&golang.OverlapCmd{
			Old: "old.pgo", New: "new.pgo", TopN: 2, GoCmd: fakeGoOverlap,
		}).Run(rt))
		assert.Contains(t, stdout.String(), "overlap 1/2 functions of the top 2")
		assert.Contains(t, stdout.String(), "share 0.50")

		rtSeq, stdoutSeq := makeRT("")
		require.NoError(t, (&golang.OverlapCmd{
			Old: "old.pgo", New: "new.pgo", TopN: 2, GoCmd: fakeGoOverlap, Sequential: true,
		}).Run(rtSeq))
		assert.Equal(t, stdout.String(), stdoutSeq.String())

		rtJ, stdoutJ := makeRT("")
		require.NoError(t, (&golang.OverlapCmd{
			Old: "old.pgo", New: "new.pgo", TopN: 2, GoCmd: fakeGoOverlap, JSON: true,
		}).Run(rtJ))
		assert.Contains(t, stdoutJ.String(), `"share": 0.5`)

		rtS, _ := makeRT("")
		require.ErrorContains(t, (&golang.OverlapCmd{
			Old: "old.pgo", New: "short.pgo", TopN: 2, GoCmd: fakeGoOverlap,
		}).Run(rtS), "not comparable")
	})
}

func TestPGOCollectAndBench(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	cfgPath := filepath.Join(dir, "collect.yaml")
	cfgYAML := `package: ./internal/fleet
focus: relay/
ignore: testhelpers
hide: raw
timeout: 10m
profileEnv: SELF_PROF
groups:
  - name: steady
    tags: pgo
    pattern: ^TestSteady$
    selfProfile: true
  - name: stores
    pattern: ^TestStores$
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))
	fakeGoCollect := filepath.Join(dir, "go-collect")
	testhelpers.WriteExec(t, fakeGoCollect, `#!/bin/sh
if [ "$1" = "test" ]; then
  if [ -n "$SELF_PROF" ]; then
    echo "prof" > "$SELF_PROF"
  fi
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-cpuprofile" ]; then echo "prof" > "$arg"; fi
    prev="$arg"
  done
  exit 0
fi
if [ "$1" = "tool" ] && [ "$2" = "pprof" ]; then
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-output" ]; then echo "merged" > "$arg"; fi
    prev="$arg"
  done
  echo "Duration: 2s, Total samples = 1.5s (75%)"
  exit 0
fi
exit 1
`)
	outProf := filepath.Join(dir, "out", "merged.pgo")
	rt, stdout := makeRT("")
	require.NoError(t, (&golang.CollectCmd{
		Config: cfgPath, Out: outProf, Dir: dir, GoCmd: fakeGoCollect,
	}).Run(rt))
	assert.Contains(t, stdout.String(), "group steady: 1.5s in the process, 1.5s filtered")
	assert.Contains(t, stdout.String(), "group stores: 1.5s in the process, 1.5s filtered")
	data, err := os.ReadFile(outProf)
	require.NoError(t, err)
	assert.Equal(t, "merged\n", string(data))

	t.Run("bench builds concurrently, runs interleaved rounds, and runs benchstat", func(t *testing.T) {
		t.Parallel()
		bDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(bDir, "pkg"), 0o750))
		fakeGoBench := filepath.Join(bDir, "go-bench")
		testhelpers.WriteExec(t, fakeGoBench, `#!/bin/sh
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then
    printf '#!/bin/sh\necho "BenchmarkX 100 10 ns/op"\n' > "$arg"
    chmod 700 "$arg"
  fi
  prev="$arg"
done
`)
		fakeBenchstat := filepath.Join(bDir, "fake-benchstat")
		testhelpers.WriteExec(t, fakeBenchstat, "#!/bin/sh\necho 'sec/op: 10ns'\n")
		outDir := filepath.Join(bDir, "out")
		rtB, stdoutB := makeRT("")
		require.NoError(t, (&golang.BenchCmd{
			OutDir:    outDir,
			Variants:  []string{"off=off", "new=cand.pgo"},
			Packages:  []string{".", "./pkg"},
			Dir:       bDir,
			Count:     2,
			BenchTime: "10ms",
			GoCmd:     fakeGoBench,
			Benchstat: fakeBenchstat,
		}).Run(rtB))
		assert.Contains(t, stdoutB.String(), "### .")
		assert.Contains(t, stdoutB.String(), "### ./pkg")
		assert.Contains(t, stdoutB.String(), "sec/op: 10ns")
	})
}

func TestPGOPRBodyAndOpenPR(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "top.txt"), []byte("pkg.Eval"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "overlap.txt"), []byte("share 0.90\n"), 0o600))

	rt, stdout := makeRT("")
	require.NoError(t, (&golang.PRBodyCmd{
		Dir: dir, Commit: strings.Repeat("a", 40), Date: "2026-12-31", Issue: "Part of #84",
	}).Run(rt))
	assert.Contains(t, stdout.String(), "Date: 2026-12-31")
	assert.Contains(t, stdout.String(), "pkg.Eval")
	assert.Contains(t, stdout.String(), "share 0.90")
	assert.Contains(t, stdout.String(), "Part of #84")

	fakeGo := filepath.Join(dir, "fake-go")
	testhelpers.WriteExec(t, fakeGo, "#!/bin/sh\necho 'Showing nodes accounting for 1s, 100% of 1s total'\n")
	prof := filepath.Join(dir, "new.pgo")
	require.NoError(t, os.WriteFile(prof, bytes.Repeat([]byte("p"), 5000), 0o600))
	bodyFile := filepath.Join(dir, "body.md")
	require.NoError(t, os.WriteFile(bodyFile, []byte("body\n"), 0o600))

	tests := []struct {
		name      string
		existing  string
		openPR    string
		tokenKind string
		wantLog   []string
		noLog     []string
	}{
		{
			name:      "new branch and PR with github token dispatches workflow",
			tokenKind: "github",
			wantLog: []string{
				"api repos/o/r/git/refs",
				"api graphql",
				"pr create",
				"workflow run ci.yml",
				"pr merge",
			},
		},
		{
			name:      "open PR commits on top and custom token skips dispatch",
			existing:  strings.Repeat("1", 40),
			openPR:    "7",
			tokenKind: "custom",
			wantLog:   []string{"api graphql", "pr edit 7", "pr merge 7"},
			noLog:     []string{"workflow run"},
		},
		{
			name:      "stale branch without open PR is recreated",
			existing:  strings.Repeat("2", 40),
			tokenKind: "github",
			wantLog:   []string{"-X DELETE", "api repos/o/r/git/refs", "pr create"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tDir := t.TempDir()
			logFile := filepath.Join(tDir, "gh.log")
			fakeGH := filepath.Join(tDir, "fake-gh")
			script := fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
case "$*" in
  "pr list"*)
    if [ -n %q ]; then echo %q
    elif grep -q "^pr create" %q; then echo 9
    fi
    ;;
  "api repos/o/r/git/ref/heads/main"*) echo %s ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*)
    if [ -n %q ]; then echo %q; else exit 1; fi
    ;;
  "api repos/o/r/compare/"*) echo 3 ;;
  "api graphql"*) echo %s ;;
esac
`, logFile, tc.openPR, tc.openPR, logFile, strings.Repeat("d", 40), tc.existing, tc.existing, strings.Repeat("b", 40))
			testhelpers.WriteExec(t, fakeGH, script)

			rtO, _ := makeRT("")
			err := (&golang.OpenPRCmd{
				Profile:     prof,
				BodyFile:    bodyFile,
				Repo:        "o/r",
				BaseSHA:     strings.Repeat("c", 40),
				Branch:      "auto/pgo",
				BaseBranch:  "main",
				ProfilePath: "cmd/relayproxy/default.pgo",
				Title:       "perf: refresh the PGO profile of the relay proxy",
				Workflow:    "ci.yml",
				TokenKind:   tc.tokenKind,
				GHBin:       fakeGH,
				GoCmd:       fakeGo,
				MinBytes:    4096,
				MaxBytes:    2097152,
			}).Run(rtO)
			require.NoError(t, err)
			logBytes, lErr := os.ReadFile(logFile)
			require.NoError(t, lErr)
			logText := string(logBytes)
			for _, w := range tc.wantLog {
				assert.Contains(t, logText, w)
			}
			for _, nw := range tc.noLog {
				assert.NotContains(t, logText, nw)
			}
		})
	}
}

func TestAntlrGenCmd(t *testing.T) {
	t.Parallel()
	jarData := []byte("fake-antlr-jar-contents")
	sum := sha256.Sum256(jarData)
	goodSHA := hex.EncodeToString(sum[:])

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(jarData)
	}))
	defer srv.Close()

	dir := t.TempDir()
	grammar := filepath.Join(dir, "JsonQuery.g4")
	require.NoError(t, os.WriteFile(grammar, []byte("grammar JsonQuery;\n"), 0o600))
	jarDir := filepath.Join(dir, "jars")
	parserOut := filepath.Join(dir, "jsonquery_parser.go")

	fakeDocker := filepath.Join(dir, "fake-docker")
	testhelpers.WriteExec(t, fakeDocker, fmt.Sprintf(`#!/bin/sh
cat > %q <<'EOF'
package parser
func f() int {
	return 1
	goto errorExit // Trick to prevent compiler error if the label is not used
}
EOF
`, parserOut))

	rt := &runtime.Runtime{
		Ctx:    context.Background(),
		Stdout: io.Discard,
		Stderr: io.Discard,
	}
	err := (&golang.AntlrGenCmd{
		Grammar:   grammar,
		Version:   "4.13.2",
		SHA256:    goodSHA,
		Image:     "eclipse-temurin:21-jre",
		JarDir:    jarDir,
		JarURL:    srv.URL + "/antlr.jar",
		StripFile: "jsonquery_parser.go",
		StripLine: "goto errorExit // Trick to prevent compiler error if the label is not used",
		Format:    []string{"jsonquery_parser.go"},
		Docker:    fakeDocker,
		GoCmd:     "go",
	}).Run(rt)
	require.NoError(t, err)
	got, err := os.ReadFile(parserOut)
	require.NoError(t, err)
	assert.NotContains(t, string(got), "goto errorExit")

	// Wrong checksum fails and does not cache bad jar.
	badJarDir := filepath.Join(dir, "bad-jars")
	err = (&golang.AntlrGenCmd{
		Grammar: grammar,
		Version: "4.13.2",
		SHA256:  strings.Repeat("0", 64),
		Image:   "eclipse-temurin:21-jre",
		JarDir:  badJarDir,
		JarURL:  srv.URL + "/antlr.jar",
		Docker:  fakeDocker,
	}).Run(rt)
	require.ErrorContains(t, err, "SHA-256 mismatch")
	_, statErr := os.Stat(filepath.Join(badJarDir, "antlr4-4.13.2-complete.jar"))
	assert.ErrorIs(t, statErr, os.ErrNotExist)
}

func TestPGOSuiteErrorBranches(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	rt := &runtime.Runtime{Ctx: context.Background(), Stdout: io.Discard, Stderr: io.Discard}
	require.ErrorContains(
		t,
		(&golang.CollectCmd{Config: filepath.Join(dir, "missing.yaml"), Out: filepath.Join(dir, "o")}).Run(rt),
		"read",
	)
	emptyCfg := filepath.Join(dir, "empty.yaml")
	require.NoError(t, os.WriteFile(emptyCfg, []byte("groups: []\n"), 0o600))
	require.ErrorContains(t, (&golang.CollectCmd{Config: emptyCfg, Out: filepath.Join(dir, "o")}).Run(rt), "empty")

	require.ErrorContains(t, (&golang.BenchCmd{OutDir: dir, Packages: []string{"."}}).Run(rt), "variant")
	require.ErrorContains(
		t,
		(&golang.BenchCmd{OutDir: dir, Variants: []string{"bad"}, Packages: []string{"."}}).Run(rt),
		"NAME=PROFILE",
	)

	require.ErrorContains(t, (&golang.PRBodyCmd{Dir: dir, Commit: strings.Repeat("a", 40)}).Run(rt), "top.txt")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "top.txt"), []byte("x"), 0o600))
	require.ErrorContains(t, (&golang.PRBodyCmd{Dir: dir, Commit: strings.Repeat("a", 40)}).Run(rt), "overlap.txt")

	require.ErrorContains(t, (&golang.OpenPRCmd{BaseSHA: "bad"}).Run(rt), "40-hex")

	// Valid CheckCmd missing suffix or bad binary.
	fakeGoFail := filepath.Join(dir, "go-fail")
	testhelpers.WriteExec(t, fakeGoFail, "#!/bin/sh\nexit 1\n")
	require.ErrorContains(t, (&golang.CheckCmd{Binary: "x", GoCmd: fakeGoFail}).Run(rt), "go version -m")
	require.ErrorContains(t, (&golang.OverlapCmd{Old: "a", New: "b", GoCmd: fakeGoFail}).Run(rt), "pprof top")

	// CollectCmd: group command fails, self-profile missing, filter error.
	badGroupCfg := filepath.Join(dir, "bad-group.yaml")
	require.NoError(t, os.WriteFile(badGroupCfg, []byte("groups:\n  - name: g\n    pattern: ^T$\n"), 0o600))
	require.ErrorContains(
		t,
		(&golang.CollectCmd{Config: badGroupCfg, Out: filepath.Join(dir, "out.pgo"), GoCmd: fakeGoFail}).Run(rt),
		"profile group g failed",
	)

	noProfGo := filepath.Join(dir, "go-noprof")
	testhelpers.WriteExec(t, noProfGo, "#!/bin/sh\nexit 0\n")
	require.ErrorContains(
		t,
		(&golang.CollectCmd{Config: badGroupCfg, Out: filepath.Join(dir, "out.pgo"), GoCmd: noProfGo}).Run(rt),
		"wrote no CPU profile",
	)

	// BenchCmd: compile failure, round failure, benchstat failure.
	require.ErrorContains(t, (&golang.BenchCmd{
		OutDir: filepath.Join(dir, "b1"), Variants: []string{"a=off"}, Packages: []string{"."}, Dir: dir, GoCmd: fakeGoFail,
	}).Run(rt), "build a .")

	failRunGo := filepath.Join(dir, "go-failrun")
	testhelpers.WriteExec(t, failRunGo, `#!/bin/sh
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then
    printf '#!/bin/sh\nexit 1\n' > "$arg"
    chmod 700 "$arg"
  fi
  prev="$arg"
done
`)
	require.ErrorContains(t, (&golang.BenchCmd{
		OutDir: filepath.Join(dir, "b2"), Variants: []string{"a=off"}, Packages: []string{"."}, Dir: dir, Count: 1, GoCmd: failRunGo,
	}).Run(rt), "benchmark failed")

	okRunGo := filepath.Join(dir, "go-okrun")
	testhelpers.WriteExec(t, okRunGo, `#!/bin/sh
prev=""
for arg in "$@"; do
  if [ "$prev" = "-o" ]; then
    printf '#!/bin/sh\necho "BenchmarkX 1 1 ns/op"\n' > "$arg"
    chmod 700 "$arg"
  fi
  prev="$arg"
done
`)
	require.ErrorContains(t, (&golang.BenchCmd{
		OutDir: filepath.Join(dir, "b3"), Variants: []string{"a=off"}, Packages: []string{"."}, Dir: dir, Count: 1, GoCmd: okRunGo, Benchstat: fakeGoFail,
	}).Run(rt), "benchstat .")

	// OpenPRCmd: gh errors across list, createBranch, commit, edit, PR not found, dispatch, merge.
	prof := filepath.Join(dir, "ok.pgo")
	require.NoError(t, os.WriteFile(prof, bytes.Repeat([]byte("z"), 5000), 0o600))
	bodyFile := filepath.Join(dir, "body.md")
	require.NoError(t, os.WriteFile(bodyFile, []byte("b\n"), 0o600))
	fakeGoOK := filepath.Join(dir, "go-ok-samples")
	testhelpers.WriteExec(t, fakeGoOK, "#!/bin/sh\necho 'Showing nodes accounting for 1s, 100% of 1s total'\n")
	baseOpen := func(gh string) *golang.OpenPRCmd {
		return &golang.OpenPRCmd{
			Profile: prof, BodyFile: bodyFile, Repo: "o/r",
			BaseSHA: strings.Repeat("c", 40), Branch: "auto/pgo", BaseBranch: "main",
			ProfilePath: "default.pgo", Title: "t", Workflow: "ci.yml", TokenKind: "github",
			GHBin: gh, GoCmd: fakeGoOK, MinBytes: 10, MaxBytes: 100000,
		}
	}
	require.ErrorContains(t, baseOpen(fakeGoFail).Run(rt), "list open PR")

	ghBadBase := filepath.Join(dir, "gh-badbase")
	testhelpers.WriteExec(t, ghBadBase, `#!/bin/sh
case "$*" in
  "pr list"*) exit 0 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) exit 1 ;;
  "api repos/o/r/git/ref/heads/main"*) echo "not-a-sha" ;;
esac
`)
	require.ErrorContains(t, baseOpen(ghBadBase).Run(rt), "not a commit id")

	ghNoOID := filepath.Join(dir, "gh-nooid")
	testhelpers.WriteExec(t, ghNoOID, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "pr list"*) exit 0 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) exit 1 ;;
  "api repos/o/r/git/ref/heads/main"*) echo %s ;;
  "api repos/o/r/git/refs"*) exit 0 ;;
  "api graphql"*) exit 0 ;;
esac
`, strings.Repeat("a", 40)))
	require.ErrorContains(t, baseOpen(ghNoOID).Run(rt), "returned no commit")

	ghNoPR := filepath.Join(dir, "gh-nopr")
	testhelpers.WriteExec(t, ghNoPR, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "pr list"*) exit 0 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) exit 1 ;;
  "api repos/o/r/git/ref/heads/main"*) echo %s ;;
  "api repos/o/r/git/refs"*) exit 0 ;;
  "api graphql"*) echo %s ;;
  "pr create"*) exit 0 ;;
esac
`, strings.Repeat("a", 40), strings.Repeat("b", 40)))
	require.ErrorContains(t, baseOpen(ghNoPR).Run(rt), "not found after creation")

	// AntlrGenCmd: cached jar hit, stale jar re-download, HTTP 404, missing strip pattern.
	jarData := []byte("cached-jar")
	sum := sha256.Sum256(jarData)
	goodSHA := hex.EncodeToString(sum[:])
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/404" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write(jarData)
	}))
	defer srv.Close()

	grammar := filepath.Join(dir, "G.g4")
	require.NoError(t, os.WriteFile(grammar, []byte("grammar G;\n"), 0o600))
	jarDir := filepath.Join(dir, "jcache")
	require.NoError(t, os.MkdirAll(jarDir, 0o750))
	jarPath := filepath.Join(jarDir, "antlr4-4.13.2-complete.jar")
	require.NoError(t, os.WriteFile(jarPath, []byte("corrupt"), 0o600))
	pOut := filepath.Join(dir, "out_parser.go")
	noLineDocker := filepath.Join(dir, "docker-noline")
	testhelpers.WriteExec(t, noLineDocker, fmt.Sprintf("#!/bin/sh\necho 'package p' > %q\n", pOut))

	err := (&golang.AntlrGenCmd{
		Grammar: grammar, Version: "4.13.2", SHA256: goodSHA,
		Image: "img", JarDir: jarDir, JarURL: srv.URL + "/ok",
		StripFile: "out_parser.go", StripLine: "goto errorExit",
		Docker: noLineDocker, GoCmd: "go",
	}).Run(rt)
	require.ErrorContains(t, err, "strip pattern not found")

	// HTTP 404 download error.
	err = (&golang.AntlrGenCmd{
		Grammar: grammar, Version: "4.13.2", SHA256: goodSHA,
		Image: "img", JarDir: filepath.Join(dir, "j404"), JarURL: srv.URL + "/404",
		Docker: noLineDocker,
	}).Run(rt)
	require.ErrorContains(t, err, "HTTP 404")

	// Cached jar hit succeeds with missing StripFile ignored when empty.
	require.NoError(t, (&golang.AntlrGenCmd{
		Grammar: grammar, Version: "4.13.2", SHA256: goodSHA,
		Image: "img", JarDir: jarDir, JarURL: srv.URL + "/404",
		Docker: noLineDocker,
	}).Run(rt))

	// OpenPRCmd: edit, dispatch, merge, delete stale branch errors.
	ghEditFail := filepath.Join(dir, "gh-editfail")
	testhelpers.WriteExec(t, ghEditFail, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "pr list"*) echo 7 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) echo %s ;;
  "api repos/o/r/compare/"*) echo 0 ;;
  "api graphql"*) echo %s ;;
  "pr edit"*) exit 1 ;;
esac
`, strings.Repeat("a", 40), strings.Repeat("b", 40)))
	require.ErrorContains(t, baseOpen(ghEditFail).Run(rt), "edit PR #7")

	ghDelFail := filepath.Join(dir, "gh-delfail")
	testhelpers.WriteExec(t, ghDelFail, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "pr list"*) exit 0 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) echo %s ;;
  "api -X DELETE"*) exit 1 ;;
esac
`, strings.Repeat("a", 40)))
	require.ErrorContains(t, baseOpen(ghDelFail).Run(rt), "delete stale branch")

	ghDispFail := filepath.Join(dir, "gh-dispfail")
	testhelpers.WriteExec(t, ghDispFail, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "pr list"*) echo 7 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) echo %s ;;
  "api repos/o/r/compare/"*) echo 0 ;;
  "api graphql"*) echo %s ;;
  "pr edit"*) exit 0 ;;
  "workflow run"*) exit 1 ;;
esac
`, strings.Repeat("a", 40), strings.Repeat("b", 40)))
	require.ErrorContains(t, baseOpen(ghDispFail).Run(rt), "dispatch ci.yml")

	ghMergeFail := filepath.Join(dir, "gh-mergefail")
	testhelpers.WriteExec(t, ghMergeFail, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "pr list"*) echo 7 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) echo %s ;;
  "api repos/o/r/compare/"*) echo 0 ;;
  "api graphql"*) echo %s ;;
  "pr edit"*) exit 0 ;;
  "workflow run"*) exit 0 ;;
  "pr merge"*) exit 1 ;;
esac
`, strings.Repeat("a", 40), strings.Repeat("b", 40)))
	require.ErrorContains(t, baseOpen(ghMergeFail).Run(rt), "enable auto-merge")

	ghCreatePRFail := filepath.Join(dir, "gh-createprfail")
	testhelpers.WriteExec(t, ghCreatePRFail, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "pr list"*) exit 0 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) exit 1 ;;
  "api repos/o/r/git/ref/heads/main"*) echo %s ;;
  "api repos/o/r/git/refs"*) exit 0 ;;
  "api graphql"*) echo %s ;;
  "pr create"*) exit 1 ;;
esac
`, strings.Repeat("a", 40), strings.Repeat("b", 40)))
	require.ErrorContains(t, baseOpen(ghCreatePRFail).Run(rt), "create PR")

	ghCommitFail := filepath.Join(dir, "gh-commitfail")
	testhelpers.WriteExec(t, ghCommitFail, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "pr list"*) echo 7 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) echo %s ;;
  "api repos/o/r/compare/"*) echo 0 ;;
  "api graphql"*) exit 1 ;;
esac
`, strings.Repeat("a", 40)))
	require.ErrorContains(t, baseOpen(ghCommitFail).Run(rt), "commit profile")

	// AntlrGenCmd: docker failure, missing strip file, gofmt failure.
	require.ErrorContains(t, (&golang.AntlrGenCmd{
		Grammar: grammar, Version: "4.13.2", SHA256: goodSHA,
		Image: "img", JarDir: jarDir, JarURL: srv.URL + "/ok",
		Docker: fakeGoFail,
	}).Run(rt), "run antlr in docker")

	require.ErrorContains(t, (&golang.AntlrGenCmd{
		Grammar: grammar, Version: "4.13.2", SHA256: goodSHA,
		Image: "img", JarDir: jarDir, JarURL: srv.URL + "/ok",
		StripFile: "does_not_exist.go", StripLine: "goto",
		Docker: noLineDocker,
	}).Run(rt), "read")

	require.ErrorContains(t, (&golang.AntlrGenCmd{
		Grammar: grammar, Version: "4.13.2", SHA256: goodSHA,
		Image: "img", JarDir: jarDir, JarURL: srv.URL + "/ok",
		Format: []string{"out_parser.go"},
		Docker: noLineDocker, GoCmd: fakeGoFail,
	}).Run(rt), "resolve GOROOT")

	// CollectCmd: merge fails, filter fails.
	failFilterGo := filepath.Join(dir, "go-failfilter")
	testhelpers.WriteExec(t, failFilterGo, `#!/bin/sh
if [ "$1" = "test" ]; then
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-cpuprofile" ]; then echo "prof" > "$arg"; fi
    prev="$arg"
  done
  exit 0
fi
exit 1
`)
	require.ErrorContains(t, (&golang.CollectCmd{
		Config: badGroupCfg, Out: filepath.Join(dir, "fail-filter.pgo"), GoCmd: failFilterGo,
	}).Run(rt), "filter profile group")

	failMergeGo := filepath.Join(dir, "go-failmerge")
	testhelpers.WriteExec(t, failMergeGo, `#!/bin/sh
if [ "$1" = "test" ]; then
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-cpuprofile" ]; then echo "prof" > "$arg"; fi
    prev="$arg"
  done
  exit 0
fi
if [ "$1" = "tool" ] && [ "$2" = "pprof" ]; then
  case "$*" in
    *fail-merge.pgo*) exit 1 ;;
  esac
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-output" ]; then echo "ok" > "$arg"; fi
    prev="$arg"
  done
  exit 0
fi
exit 1
`)
	require.ErrorContains(t, (&golang.CollectCmd{
		Config: badGroupCfg, Out: filepath.Join(dir, "fail-merge.pgo"), GoCmd: failMergeGo,
	}).Run(rt), "merge profiles")

	// PRBodyCmd defaults Date to today UTC and appends trailing newlines.
	pbDir := filepath.Join(dir, "pb")
	require.NoError(t, os.MkdirAll(pbDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(pbDir, "top.txt"), []byte("fnA"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(pbDir, "overlap.txt"), []byte("share 0.5"), 0o600))
	var pbOut bytes.Buffer
	rtPB := &runtime.Runtime{Ctx: context.Background(), Stdout: &pbOut, Stderr: io.Discard}
	require.NoError(t, (&golang.PRBodyCmd{Dir: pbDir, Commit: strings.Repeat("a", 40)}).Run(rtPB))
	assert.Contains(t, pbOut.String(), "fnA\n```\n")
	assert.Contains(t, pbOut.String(), "share 0.5\n```\n")

	// OpenPRCmd rejects invalid profile size and createBranch failure.
	smallProf := filepath.Join(dir, "small.pgo")
	require.NoError(t, os.WriteFile(smallProf, []byte("x"), 0o600))
	tooSmall := baseOpen(ghNoPR)
	tooSmall.Profile = smallProf
	require.ErrorContains(t, tooSmall.Run(rt), "below minimum")

	ghCreateBranchFail := filepath.Join(dir, "gh-cbfail")
	testhelpers.WriteExec(t, ghCreateBranchFail, fmt.Sprintf(`#!/bin/sh
case "$*" in
  "pr list"*) exit 0 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) exit 1 ;;
  "api repos/o/r/git/ref/heads/main"*) echo %s ;;
  "api repos/o/r/git/refs"*) exit 1 ;;
esac
`, strings.Repeat("a", 40)))
	require.ErrorContains(t, baseOpen(ghCreateBranchFail).Run(rt), "create branch")

	// AntlrGenCmd with absolute Format/StripFile path hits cached jar cleanly.
	absOut := filepath.Join(dir, "abs_parser.go")
	absDocker := filepath.Join(dir, "docker-abs")
	testhelpers.WriteExec(t, absDocker, fmt.Sprintf(`#!/bin/sh
cat > %q <<'EOF'
package p
func a() {
	goto errorExit
}
EOF
`, absOut))
	require.NoError(t, (&golang.AntlrGenCmd{
		Grammar: grammar, Version: "4.13.2", SHA256: goodSHA,
		Image: "img", JarDir: jarDir, JarURL: srv.URL + "/404",
		StripFile: absOut, StripLine: "goto errorExit",
		Format: []string{absOut},
		Docker: absDocker, GoCmd: "go",
	}).Run(rt))

	// BenchCmd with Count=0 defaults to 1 round and writes tables; OutDir as file fails.
	outAsFile := filepath.Join(dir, "not-a-dir")
	require.NoError(t, os.WriteFile(outAsFile, []byte("x"), 0o600))
	require.Error(t, (&golang.BenchCmd{
		OutDir: outAsFile, Variants: []string{"a=off"}, Packages: []string{"."}, Dir: dir, GoCmd: okRunGo,
	}).Run(rt))
	fakeBS := filepath.Join(dir, "bs-ok")
	testhelpers.WriteExec(t, fakeBS, "#!/bin/sh\necho ok\n")
	require.NoError(t, (&golang.BenchCmd{
		OutDir: filepath.Join(dir, "b-zero"), Variants: []string{"a=off"}, Packages: []string{"."},
		Dir: dir, Count: 0, BenchTime: "1ms", GoCmd: okRunGo, Benchstat: fakeBS,
	}).Run(rt))

	// CollectCmd with explicit ProfileDir and pprof emitting no duration line.
	profDir := filepath.Join(dir, "explicit-prof")
	noDurGo := filepath.Join(dir, "go-nodur")
	testhelpers.WriteExec(t, noDurGo, `#!/bin/sh
if [ "$1" = "test" ]; then
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-cpuprofile" ]; then echo "prof" > "$arg"; fi
    prev="$arg"
  done
  exit 0
fi
if [ "$1" = "tool" ] && [ "$2" = "pprof" ]; then
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-output" ]; then echo "merged" > "$arg"; fi
    prev="$arg"
  done
  echo "no duration line"
  exit 0
fi
exit 1
`)
	var colOut bytes.Buffer
	rtCol := &runtime.Runtime{Ctx: context.Background(), Stdout: &colOut, Stderr: io.Discard}
	require.NoError(t, (&golang.CollectCmd{
		Config: badGroupCfg, Out: filepath.Join(dir, "nodur.pgo"),
		ProfileDir: profDir, Dir: dir, GoCmd: noDurGo,
	}).Run(rtCol))
	assert.Contains(t, colOut.String(), "unknown in the process")

	// CollectCmd error paths: ProfileDir is a file, Out parent is a file, invalid YAML.
	require.Error(t, (&golang.CollectCmd{
		Config: badGroupCfg, Out: filepath.Join(dir, "x.pgo"), ProfileDir: outAsFile, GoCmd: noDurGo,
	}).Run(rt))
	require.Error(t, (&golang.CollectCmd{
		Config: badGroupCfg, Out: filepath.Join(outAsFile, "x.pgo"), GoCmd: noDurGo,
	}).Run(rt))
	badYAML := filepath.Join(dir, "bad.yaml")
	require.NoError(t, os.WriteFile(badYAML, []byte("unknownField: true\n"), 0o600))
	require.ErrorContains(t, (&golang.CollectCmd{Config: badYAML, Out: filepath.Join(dir, "x.pgo")}).Run(rt), "parse")

	// OpenPRCmd: createBranch fails reading head of base branch.
	ghReadBaseFail := filepath.Join(dir, "gh-readbasefail")
	testhelpers.WriteExec(t, ghReadBaseFail, `#!/bin/sh
case "$*" in
  "pr list"*) exit 0 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) exit 1 ;;
  "api repos/o/r/git/ref/heads/main"*) exit 1 ;;
esac
`)
	require.ErrorContains(t, baseOpen(ghReadBaseFail).Run(rt), "read head of main")

	// AntlrGenCmd: JarDir is a regular file.
	require.Error(t, (&golang.AntlrGenCmd{
		Grammar: grammar, Version: "4.13.2", SHA256: goodSHA,
		Image: "img", JarDir: outAsFile, JarURL: srv.URL + "/ok",
		Docker: noLineDocker,
	}).Run(rt))

	// Review regressions:
	// 1. ValidateCmd rejects zero-sample pprof output when RequireSamples is true.
	zeroGo := filepath.Join(dir, "go-zero")
	testhelpers.WriteExec(t, zeroGo, "#!/bin/sh\necho 'Showing nodes accounting for 0, 0% of 0 total'\n")
	require.ErrorContains(t, (&golang.ValidateCmd{
		Profile: prof, GoCmd: zeroGo, RequireSamples: true,
	}).Run(rt), "has no samples")

	// 2. CheckCmd parses quoted -pgo= paths containing spaces.
	quotedGo := filepath.Join(dir, "go-quoted")
	testhelpers.WriteExec(t, quotedGo, "#!/bin/sh\nprintf '\\tbuild\\t-pgo=\"/tmp/has space/default.pgo\"\\n'\n")
	var qOut bytes.Buffer
	require.NoError(t, (&golang.CheckCmd{
		Binary: "b", ExpectSuffix: "/has space/default.pgo", GoCmd: quotedGo,
	}).Run(&runtime.Runtime{Ctx: context.Background(), Stdout: &qOut, Stderr: io.Discard}))
	assert.Contains(t, qOut.String(), "/tmp/has space/default.pgo")

	// 3. CollectCmd rejects stale g.pprof on SelfProfile group when test writes no self profile.
	staleDir := filepath.Join(dir, "stale-prof")
	require.NoError(t, os.MkdirAll(staleDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(staleDir, "sg.pprof"), []byte("stale"), 0o600))
	staleCfg := filepath.Join(dir, "stale.yaml")
	require.NoError(
		t,
		os.WriteFile(
			staleCfg,
			[]byte("profileEnv: SP\ngroups:\n  - name: sg\n    pattern: ^T$\n    selfProfile: true\n"),
			0o600,
		),
	)
	noWriteGo := filepath.Join(dir, "go-nowrite")
	testhelpers.WriteExec(t, noWriteGo, "#!/bin/sh\nexit 0\n")
	require.ErrorContains(t, (&golang.CollectCmd{
		Config: staleCfg, Out: filepath.Join(dir, "stale-out.pgo"), ProfileDir: staleDir, GoCmd: noWriteGo,
	}).Run(rt), "wrote no self profile")

	// 4. CollectCmd propagates final pprof -top failure.
	failTopGo := filepath.Join(dir, "go-failtop")
	testhelpers.WriteExec(t, failTopGo, `#!/bin/sh
if [ "$1" = "test" ]; then
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-cpuprofile" ]; then echo "prof" > "$arg"; fi
    prev="$arg"
  done
  exit 0
fi
if [ "$1" = "tool" ] && [ "$2" = "pprof" ] && [ "$3" = "-top" ]; then
  case "$*" in
    *fail-top.pgo*) exit 1 ;;
  esac
  echo "Duration: 1s, Total samples = 1s (100%)"
  exit 0
fi
prev=""
for arg in "$@"; do
  if [ "$prev" = "-output" ]; then echo "ok" > "$arg"; fi
  prev="$arg"
done
exit 0
`)
	require.ErrorContains(t, (&golang.CollectCmd{
		Config: badGroupCfg, Out: filepath.Join(dir, "fail-top.pgo"), GoCmd: failTopGo,
	}).Run(rt), "report top nodes")

	// 5. BenchCmd keeps . and ./root distinct without artifact collision.
	colDir := filepath.Join(dir, "col-bench")
	require.NoError(t, os.MkdirAll(filepath.Join(colDir, "root"), 0o750))
	colOutDir := filepath.Join(dir, "col-out")
	var bcOut bytes.Buffer
	require.NoError(t, (&golang.BenchCmd{
		OutDir: colOutDir, Variants: []string{"a=off"}, Packages: []string{".", "./root"},
		Dir: colDir, Count: 1, BenchTime: "1ms", GoCmd: okRunGo, Benchstat: fakeBS,
	}).Run(&runtime.Runtime{Ctx: context.Background(), Stdout: &bcOut, Stderr: io.Discard}))
	assert.Contains(t, bcOut.String(), "### .\n")
	assert.Contains(t, bcOut.String(), "### ./root\n")
	entries, eErr := os.ReadDir(filepath.Join(colOutDir, "a"))
	require.NoError(t, eErr)
	assert.Len(t, entries, 4) // 2 binaries + 2 logs

	// 6. AntlrGenCmd stripExactLine preserves larger lines containing needle as substring.
	subOut := filepath.Join(dir, "sub_parser.go")
	subDocker := filepath.Join(dir, "docker-sub")
	testhelpers.WriteExec(t, subDocker, fmt.Sprintf(`#!/bin/sh
cat > %q <<'EOF'
package p
func a(failed bool) {
	if failed { goto errorExit }
	goto errorExit
}
EOF
`, subOut))
	require.NoError(t, (&golang.AntlrGenCmd{
		Grammar: grammar, Version: "4.13.2", SHA256: goodSHA,
		Image: "img", JarDir: jarDir, JarURL: srv.URL + "/404",
		StripFile: subOut, StripLine: "goto errorExit",
		Docker: subDocker, GoCmd: "go",
	}).Run(rt))
	subGot, sErr := os.ReadFile(subOut)
	require.NoError(t, sErr)
	assert.Contains(t, string(subGot), "if failed { goto errorExit }")
	assert.NotContains(t, string(subGot), "\tgoto errorExit\n")

	// Claude review regressions:
	// 7. gh stderr preserved with PGO_PR_TOKEN hint on 403.
	gh403 := filepath.Join(dir, "gh-403")
	testhelpers.WriteExec(t, gh403, "#!/bin/sh\necho 'HTTP 403: Resource not accessible by integration' >&2\nexit 1\n")
	err403 := baseOpen(gh403).Run(rt)
	require.ErrorContains(t, err403, "Resource not accessible by integration")
	require.ErrorContains(t, err403, "PGO_PR_TOKEN")

	// 8. Branch equal to BaseBranch refused; empty TokenKind defaults to github; invalid TokenKind returns ExitUsage.
	eqBranch := baseOpen(gh403)
	eqBranch.Branch = "main"
	require.ErrorContains(t, eqBranch.Run(rt), "must differ from base-branch")

	badTok := baseOpen(gh403)
	badTok.TokenKind = "bogus"
	assert.Equal(t, runtime.ExitUsage, runtime.ExitCodeOf(badTok.Run(rt)))

	emptyTok := baseOpen(gh403)
	emptyTok.TokenKind = ""
	require.ErrorContains(t, emptyTok.Run(rt), "PGO_PR_TOKEN")

	// 9. PRBodyCmd renders optional workload.txt, sources.txt, merging.txt sections.
	secDir := filepath.Join(dir, "pb-sections")
	require.NoError(t, os.MkdirAll(secDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(secDir, "top.txt"), []byte("fn1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(secDir, "overlap.txt"), []byte("share 0.8\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(secDir, "workload.txt"), []byte("wrk details"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(secDir, "sources.txt"), []byte("src details\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(secDir, "merging.txt"), []byte("mrg details"), 0o600))
	var secOut bytes.Buffer
	require.NoError(t, (&golang.PRBodyCmd{Dir: secDir, Commit: strings.Repeat("a", 40)}).Run(
		&runtime.Runtime{Ctx: context.Background(), Stdout: &secOut, Stderr: io.Discard},
	))
	assert.Contains(t, secOut.String(), "## Workload\n\nwrk details\n")
	assert.Contains(t, secOut.String(), "## Profile sources\n\nsrc details\n")
	assert.Contains(t, secOut.String(), "## Merging\n\nmrg details\n")

	// 10. OpenPRCmd passes isCrossRepository == false filter to gh pr list.
	jqLog := filepath.Join(dir, "jq.log")
	ghLog := filepath.Join(dir, "gh-jq")
	testhelpers.WriteExec(t, ghLog, fmt.Sprintf(`#!/bin/sh
echo "$*" >> %q
case "$*" in
  "pr list"*) exit 0 ;;
  "api repos/o/r/git/ref/heads/auto/pgo"*) exit 1 ;;
  "api repos/o/r/git/ref/heads/main"*) echo %s ;;
  "api repos/o/r/git/refs"*) exit 0 ;;
  "api graphql"*) echo %s ;;
  "pr create"*) exit 1 ;;
esac
`, jqLog, strings.Repeat("a", 40), strings.Repeat("b", 40)))
	_ = baseOpen(ghLog).Run(rt)
	jqBytes, jqErr := os.ReadFile(jqLog)
	require.NoError(t, jqErr)
	assert.Contains(t, string(jqBytes), "select(.isCrossRepository == false)")

	// 11. CollectCmd preserves caller env over config DefaultEnv.
	envCfg := filepath.Join(dir, "env.yaml")
	require.NoError(
		t,
		os.WriteFile(
			envCfg,
			[]byte("env:\n  - PATH=/should/not/override\ngroups:\n  - name: eg\n    pattern: ^T$\n"),
			0o600,
		),
	)
	envGo := filepath.Join(dir, "go-env")
	testhelpers.WriteExec(t, envGo, `#!/bin/sh
if [ "$1" = "test" ]; then
  if [ "$PATH" = "/should/not/override" ]; then exit 2; fi
  prev=""
  for arg in "$@"; do
    if [ "$prev" = "-cpuprofile" ]; then echo "prof" > "$arg"; fi
    prev="$arg"
  done
  exit 0
fi
prev=""
for arg in "$@"; do
  if [ "$prev" = "-output" ]; then echo "ok" > "$arg"; fi
  prev="$arg"
done
echo "Duration: 1s, Total samples = 1s (100%)"
`)
	require.NoError(t, (&golang.CollectCmd{
		Config: envCfg, Out: filepath.Join(dir, "env.pgo"), GoCmd: envGo,
	}).Run(rt))
}
