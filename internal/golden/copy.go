package golden

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// The modes a written file gets: those git can record.
const (
	modeRegular    os.FileMode = 0o644
	modeExecutable os.FileMode = 0o755
)

// CopyCmd copies files from a clean git checkout, applies text replacements,
// and writes (or verifies) a JSON manifest with the source commit and SHA-256 hashes.
type CopyCmd struct {
	Config string `required:"" help:"YAML or JSON config describing files, replacements, and manifest." name:"config"`
	Source string `required:"" help:"Path to the source git checkout." name:"source"`
	Root   string `default:"." help:"Destination repository root that config paths are relative to." name:"root"`
	Check  bool   `help:"Verify destination files and manifest match without writing." name:"check"`
	JSON   bool   `help:"Write the result as JSON on stdout." name:"json"`
	Git    string `default:"git" env:"GIT" help:"Git executable to invoke." name:"git"`
}

type copyConfig struct {
	Repository   string            `yaml:"repository"`
	SourceSubdir string            `yaml:"sourceSubdir"`
	TargetDir    string            `yaml:"targetDir"`
	Manifest     string            `yaml:"manifest"`
	Rewritten    string            `yaml:"rewritten"`
	Replacements []copyReplacement `yaml:"replacements"`
	Files        []copyFileSpec    `yaml:"files"`
}

type copyReplacement struct {
	Find         string `yaml:"find"`
	FindBase64   string `yaml:"findBase64"`
	Replace      string `yaml:"replace"`
	resolved     []byte
	replaceBytes []byte
}

type copyFileSpec struct {
	From string `yaml:"from"`
	To   string `yaml:"to"`
}

type fileHashEntry struct {
	Key  string
	Hash string
}

type orderedFileHashes []fileHashEntry

// MarshalJSON encodes file hash entries in their exact configuration order.
func (o orderedFileHashes) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, e := range o {
		if i > 0 {
			buf.WriteByte(',')
		}
		k, err := json.Marshal(e.Key)
		if err != nil {
			return nil, err
		}
		v, err := json.Marshal(e.Hash)
		if err != nil {
			return nil, err
		}
		buf.Write(k)
		buf.WriteByte(':')
		buf.Write(v)
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

type sourceManifest struct {
	Repository string            `json:"repository"`
	Commit     string            `json:"commit"`
	Rewritten  string            `json:"rewritten,omitempty"`
	Files      orderedFileHashes `json:"files"`
}

type copyResult struct {
	State  string `json:"state"`
	Path   string `json:"path"`
	Detail string `json:"detail,omitempty"`
}

type copyReport struct {
	Repository string            `json:"repository"`
	Commit     string            `json:"commit"`
	Manifest   string            `json:"manifest"`
	Files      orderedFileHashes `json:"files"`
	Results    []copyResult      `json:"results"`
	Failed     int               `json:"failed"`
	// note is added to the error of a run that stopped part way.
	note string
}

type preparedFile struct {
	to     string
	data   []byte
	digest string
	mode   os.FileMode
	err    string
}

type writeOutcome struct {
	state  string
	detail string
}

// Run copies or checks shared fixture files against a clean source git commit.
func (c *CopyCmd) Run(rt *runtime.Runtime) error {
	cfg, err := loadCopyConfig(c.Config)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: err}
	}
	rootAbs, err := filepath.Abs(c.Root)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("resolve root: %w", err)}
	}
	srcAbs, err := filepath.Abs(c.Source)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitUsage, Err: fmt.Errorf("resolve source: %w", err)}
	}
	gitBin := c.Git
	if gitBin == "" {
		gitBin = "git"
	}

	srcRelPaths := make([]string, len(cfg.Files))
	for i, f := range cfg.Files {
		srcRel := f.From
		if cfg.SourceSubdir != "" {
			srcRel = path.Join(cfg.SourceSubdir, f.From)
		}
		srcRelPaths[i] = srcRel
	}

	// Run git rev-parse, status, and ls-tree concurrently to save two subprocess round-trips.
	var (
		commit    string
		dirtyErr  error
		tracked   map[string]os.FileMode
		trackErr  error
		commitErr error
		gitWG     sync.WaitGroup
	)
	gitWG.Add(3)
	go func() {
		defer gitWG.Done()
		revOut, rErr := proc.Command(rt.Ctx, gitBin, "-C", srcAbs, "rev-parse", "HEAD").Output()
		if rErr != nil {
			commitErr = fmt.Errorf("read source HEAD commit: %w", rErr)
			return
		}
		commit = strings.TrimSpace(string(revOut))
	}()
	go func() {
		defer gitWG.Done()
		statusArgs := []string{"-C", srcAbs, "status", "--porcelain"}
		if cfg.SourceSubdir != "" {
			statusArgs = append(statusArgs, "--", filepath.FromSlash(cfg.SourceSubdir))
		}
		statusOut, sErr := proc.Command(rt.Ctx, gitBin, statusArgs...).Output()
		if sErr != nil {
			dirtyErr = fmt.Errorf("check source status: %w", sErr)
			return
		}
		if len(bytes.TrimSpace(statusOut)) > 0 {
			dirtyErr = errors.New("source files are not clean")
		}
	}()
	go func() {
		defer gitWG.Done()
		tracked, trackErr = verifyTrackedRegularFiles(rt.Ctx, gitBin, srcAbs, "HEAD", srcRelPaths)
	}()
	gitWG.Wait()
	if commitErr != nil {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: commitErr}
	}
	if dirtyErr != nil {
		if strings.Contains(dirtyErr.Error(), "not clean") {
			return &runtime.ExitError{
				Code: runtime.ExitFailure,
				Err:  fmt.Errorf("source files are not those of commit %s", commit),
			}
		}
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: dirtyErr}
	}
	if trackErr != nil {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: trackErr}
	}

	srcRoot, err := os.OpenRoot(srcAbs)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: fmt.Errorf("open source root: %w", err)}
	}
	defer func() { _ = srcRoot.Close() }()

	dstRoot, err := os.OpenRoot(rootAbs)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: fmt.Errorf("open destination root: %w", err)}
	}
	defer func() { _ = dstRoot.Close() }()

	evalRootAbs, err := filepath.EvalSymlinks(rootAbs)
	if err != nil {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: fmt.Errorf("resolve destination root: %w", err)}
	}

	// Phase 1: verify, read, rewrite, and hash all source files concurrently before writing anything.
	prepared := make([]preparedFile, len(cfg.Files))
	prepareOne := func(i int) {
		f := cfg.Files[i]
		srcRel := srcRelPaths[i]
		mode, isTracked := tracked[srcRel]
		if !isTracked {
			prepared[i] = preparedFile{
				to:  f.To,
				err: fmt.Sprintf("source %s is not a tracked regular file at %s", f.From, commit),
			}
			return
		}
		raw, rErr := readRegularFileInRoot(srcRoot, srcRel)
		if rErr != nil {
			prepared[i] = preparedFile{
				to:  f.To,
				err: fmt.Sprintf("read source %s: %v", f.From, rErr),
			}
			return
		}
		data := applyCopyReplacements(raw, cfg.Replacements)
		sum := sha256.Sum256(data)
		prepared[i] = preparedFile{
			to:     f.To,
			mode:   mode,
			data:   data,
			digest: hex.EncodeToString(sum[:]),
		}
	}
	runIndexed(len(cfg.Files), prepareOne)

	rep := copyReport{
		Repository: cfg.Repository,
		Commit:     commit,
		Manifest:   cfg.Manifest,
		Files:      make(orderedFileHashes, 0, len(cfg.Files)),
		Results:    make([]copyResult, 0, len(cfg.Files)+1),
	}

	hasSourceErr := false
	for _, p := range prepared {
		if p.err != "" {
			hasSourceErr = true
			break
		}
	}

	// In write mode, abort before modifying destination files or manifest if any source failed.
	if hasSourceErr && !c.Check {
		for _, p := range prepared {
			if p.err != "" {
				rep.add(stateFail, p.to, p.err)
			} else {
				rep.Files = append(rep.Files, fileHashEntry{Key: p.to, Hash: p.digest})
			}
		}
		return finishCopyReport(rt, c.JSON, rep)
	}

	for _, p := range prepared {
		if p.err == "" {
			rep.Files = append(rep.Files, fileHashEntry{Key: p.to, Hash: p.digest})
		}
	}

	manifest := sourceManifest{
		Repository: cfg.Repository,
		Commit:     commit,
		Rewritten:  cfg.Rewritten,
		Files:      rep.Files,
	}
	manifestBytes, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal manifest: %w", err)
	}
	manifestBytes = append(manifestBytes, '\n')

	if c.Check {
		outcomes := make([]writeOutcome, len(prepared))
		runIndexed(len(prepared), func(i int) {
			p := prepared[i]
			if p.err != "" {
				outcomes[i] = writeOutcome{state: stateFail, detail: p.err}
				return
			}
			dstRel := path.Clean(path.Join(cfg.TargetDir, p.to))
			outcomes[i] = checkFileInRoot(dstRoot, dstRel, p.data)
		})
		for i, o := range outcomes {
			rep.add(o.state, prepared[i].to, o.detail)
		}
		if !hasSourceErr {
			mo := checkFileInRoot(dstRoot, cfg.Manifest, manifestBytes)
			rep.add(mo.state, cfg.Manifest, mo.detail)
		}
		return finishCopyReport(rt, c.JSON, rep)
	}

	// Nothing is printed until this returns: a write to a closed stdout or stderr kills the process,
	// which must not happen while files are staged or partly renamed.
	if err := writeCopy(rt.Ctx, dstRoot, rootAbs, evalRootAbs, &rep, cfg, prepared, manifestBytes); err != nil {
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: err}
	}
	return finishCopyReport(rt, c.JSON, rep)
}

// writeCopy stages every file and then renames them all, and records the outcomes in rep. No temporary
// file is left when it returns. It returns an error when the command is cancelled before the first
// rename; once the renames have started they are not interrupted.
func writeCopy(
	ctx context.Context,
	dstRoot *os.Root,
	rootAbs, evalRootAbs string,
	rep *copyReport,
	cfg copyConfig,
	prepared []preparedFile,
	manifest []byte,
) error {
	reserved := map[string]bool{foldCase(cfg.Manifest): true}
	for _, f := range cfg.Files {
		reserved[foldCase(path.Join(cfg.TargetDir, f.To))] = true
	}
	txn := &copyTxn{root: dstRoot, rootAbs: rootAbs, evalRootAbs: evalRootAbs, reserved: reserved}
	defer txn.discard()
	if err := stageCopy(ctx, txn, rep, cfg, prepared, manifest); err != nil {
		return err
	}
	if rep.Failed > 0 {
		return nil
	}

	// The last staged file is the manifest, so it names the commit only once every file is in place.
	for i, f := range txn.staged {
		isManifest := i == len(prepared)
		if rErr := txn.rename(f); rErr != nil {
			name := cfg.Manifest
			if !isManifest {
				name = prepared[i].to
			}
			rep.add(stateFail, name, fmt.Sprintf("write: %v", rErr))
			rep.note = fmt.Sprintf("%d of %d files replaced, manifest not updated", i, len(prepared))
			break
		}
		if isManifest {
			rep.add("manifest", cfg.Manifest, rep.Commit)
		} else {
			rep.add("copied", prepared[i].to, prepared[i].digest)
		}
	}
	return nil
}

// stageCopy writes every destination file and then the manifest to temporary files, and reports each
// one that cannot be written. It returns an error when the command is cancelled.
func stageCopy(
	ctx context.Context,
	txn *copyTxn,
	rep *copyReport,
	cfg copyConfig,
	prepared []preparedFile,
	manifest []byte,
) error {
	cancelled := func() error {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("golden copy cancelled, nothing was written: %w", err)
		}
		return nil
	}
	for _, p := range prepared {
		if err := cancelled(); err != nil {
			return err
		}
		dstRel := path.Clean(path.Join(cfg.TargetDir, p.to))
		if err := txn.stage(dstRel, p.data, p.mode); err != nil {
			rep.add(stateFail, p.to, fmt.Sprintf("write: %v", err))
		}
	}
	if err := txn.stage(cfg.Manifest, manifest, modeRegular); err != nil {
		rep.add(stateFail, cfg.Manifest, fmt.Sprintf("write: %v", err))
	}
	// Nothing is renamed yet, and the renames are not interrupted.
	return cancelled()
}

func runIndexed(n int, fn func(i int)) {
	if n <= 1 {
		for i := range n {
			fn(i)
		}
		return
	}
	workers := min(n, max(1, goruntime.GOMAXPROCS(0)))
	jobs := make(chan int, n)
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for i := range jobs {
				fn(i)
			}
		}()
	}
	for i := range n {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
}

func finishCopyReport(rt *runtime.Runtime, asJSON bool, rep copyReport) error {
	writeErr := writeCopyReport(rt.Stdout, asJSON, rep)
	if rep.Failed > 0 {
		msg := fmt.Sprintf("%d golden copy check(s) failed", rep.Failed)
		if rep.note != "" {
			msg += ": " + rep.note
		}
		return &runtime.ExitError{Code: runtime.ExitFailure, Err: errors.New(msg)}
	}
	if writeErr != nil {
		return fmt.Errorf("write report: %w", writeErr)
	}
	return nil
}

func writeCopyReport(w io.Writer, asJSON bool, rep copyReport) error {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	for _, r := range rep.Results {
		line := r.State + " " + r.Path
		if r.Detail != "" {
			line += " (" + r.Detail + ")"
		}
		if _, err := fmt.Fprintln(w, line); err != nil {
			return err
		}
	}
	return nil
}

func (r *copyReport) add(state, filePath, detail string) {
	r.Results = append(r.Results, copyResult{State: state, Path: filePath, Detail: detail})
	if state == stateFail {
		r.Failed++
	}
}

func loadCopyConfig(cfgPath string) (copyConfig, error) {
	var cfg copyConfig
	if err := decodeFile(cfgPath, &cfg); err != nil {
		return cfg, err
	}
	if strings.TrimSpace(cfg.Repository) == "" {
		return cfg, fmt.Errorf("%s: repository is not set", cfgPath)
	}
	if cfg.SourceSubdir != "" {
		if !isSafeLocalPath(cfg.SourceSubdir) {
			return cfg, fmt.Errorf("%s: sourceSubdir %q must be a local relative path", cfgPath, cfg.SourceSubdir)
		}
		cfg.SourceSubdir = path.Clean(filepath.ToSlash(cfg.SourceSubdir))
		if cfg.SourceSubdir == "." {
			cfg.SourceSubdir = ""
		}
	}
	if cfg.TargetDir == "" || !isSafeLocalPath(cfg.TargetDir) {
		return cfg, fmt.Errorf("%s: targetDir %q must be a local relative path", cfgPath, cfg.TargetDir)
	}
	cfg.TargetDir = path.Clean(filepath.ToSlash(cfg.TargetDir))
	if cfg.Manifest == "" || !isSafeLocalPath(cfg.Manifest) {
		return cfg, fmt.Errorf("%s: manifest %q must be a local relative path", cfgPath, cfg.Manifest)
	}
	cfg.Manifest = path.Clean(filepath.ToSlash(cfg.Manifest))
	if len(cfg.Files) == 0 {
		return cfg, fmt.Errorf("%s: files lists no entries", cfgPath)
	}
	for i := range cfg.Replacements {
		rep := &cfg.Replacements[i]
		hasFind := rep.Find != ""
		hasB64 := rep.FindBase64 != ""
		if hasFind == hasB64 {
			return cfg, fmt.Errorf("%s: replacement %d must set exactly one of find or findBase64", cfgPath, i+1)
		}
		if hasB64 {
			decoded, err := base64.StdEncoding.DecodeString(rep.FindBase64)
			if err != nil {
				return cfg, fmt.Errorf("%s: replacement %d has invalid base64", cfgPath, i+1)
			}
			if len(decoded) == 0 {
				return cfg, fmt.Errorf("%s: replacement %d decodes to empty string", cfgPath, i+1)
			}
			rep.resolved = decoded
		} else {
			rep.resolved = []byte(rep.Find)
		}
		rep.replaceBytes = []byte(rep.Replace)
	}

	for i := range cfg.Files {
		f := &cfg.Files[i]
		if f.From == "" || !isSafeLocalPath(f.From) {
			return cfg, fmt.Errorf("%s: file %d from %q must be a local relative path", cfgPath, i+1, f.From)
		}
		f.From = path.Clean(filepath.ToSlash(f.From))
		if f.To == "" {
			f.To = f.From
		}
		if !isSafeLocalPath(f.To) {
			return cfg, fmt.Errorf("%s: file %d to %q must be a local relative path", cfgPath, i+1, f.To)
		}
		f.To = path.Clean(filepath.ToSlash(f.To))
	}
	if err := checkDestinations(cfg); err != nil {
		return cfg, fmt.Errorf("%s: %w", cfgPath, err)
	}
	return cfg, nil
}

// foldCase returns the form of p that is equal for two paths exactly when strings.EqualFold holds: the
// Unicode simple case folding, one rune for one rune. So "ä" is "Ä", but the dotless "ı" is not "i", and
// "ß" is not "ss". Normalisation forms are not unified.
func foldCase(p string) string {
	return strings.Map(func(r rune) rune {
		least := r
		for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
			least = min(least, next)
		}
		return least
	}, p)
}

// checkDestinations rejects destinations, the manifest included, that cannot all be written. Case is
// ignored, by the rule of foldCase: a config must work on a file system that does not tell two cases apart.
func checkDestinations(cfg copyConfig) error {
	outs := make([]string, 0, len(cfg.Files)+1)
	keys := make([]string, 0, len(cfg.Files)+1) // outs, folded
	// The manifest path is reserved first so that no copied file can collide with it.
	seen := map[string]string{foldCase(cfg.Manifest): cfg.Manifest}
	for _, f := range cfg.Files {
		out := path.Join(cfg.TargetDir, f.To)
		key := foldCase(out)
		if other, ok := seen[key]; ok {
			if other == out {
				return fmt.Errorf("duplicate destination path %q", out)
			}
			return fmt.Errorf("destination paths %q and %q differ only by case", other, out)
		}
		seen[key] = out
		outs = append(outs, out)
		keys = append(keys, key)
	}
	// A destination inside another cannot be written: one would have to be both a file and a folder.
	// The config order decides which pair is reported.
	outs, keys = append(outs, cfg.Manifest), append(keys, foldCase(cfg.Manifest))
	// No output may overwrite repository metadata.
	gitDir := foldCase(".git")
	for i, key := range keys {
		if slices.Contains(strings.Split(key, "/"), gitDir) {
			return fmt.Errorf("destination path %q has a .git component", outs[i])
		}
	}
	for i, out := range outs {
		for dir := path.Dir(keys[i]); dir != "."; dir = path.Dir(dir) {
			if outer, ok := seen[dir]; ok {
				return fmt.Errorf("destination path %q is inside destination path %q", out, outer)
			}
		}
	}
	return nil
}

func isSafeLocalPath(raw string) bool {
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, `\`) {
		return false
	}
	return filepath.IsLocal(filepath.FromSlash(raw))
}

func verifyTrackedRegularFiles(
	ctx context.Context,
	gitBin, srcAbs, commit string,
	relPaths []string,
) (map[string]os.FileMode, error) {
	args := make([]string, 0, len(relPaths)+6)
	// Without --full-tree, ls-tree takes and prints paths relative to srcAbs, which may be a folder
	// below the top of the checkout. The files are read relative to the same folder.
	args = append(args, "-C", srcAbs, "ls-tree", "-z", commit, "--")
	args = append(args, relPaths...)
	out, err := proc.Command(ctx, gitBin, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("list tracked files at %s: %w", commit, err)
	}
	tracked := make(map[string]os.FileMode, len(relPaths))
	for _, entry := range bytes.Split(out, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		meta, filePath, ok := bytes.Cut(entry, []byte{'\t'})
		if !ok {
			continue
		}
		fields := strings.Fields(string(meta))
		if len(fields) < 2 {
			continue
		}
		mode, objType := fields[0], fields[1]
		if objType != "blob" || mode == "120000" {
			continue
		}
		// The mode git records, which does not depend on the umask of the checkout.
		if mode == "100755" {
			tracked[string(filePath)] = modeExecutable
		} else {
			tracked[string(filePath)] = modeRegular
		}
	}
	return tracked, nil
}

func checkNoSymlinkParents(root *os.Root, relDir string) error {
	if relDir == "" || relDir == "." {
		return nil
	}
	prefix := ""
	for _, seg := range strings.Split(relDir, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if prefix == "" {
			prefix = seg
		} else {
			prefix = prefix + "/" + seg
		}
		info, err := root.Lstat(prefix)
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("path component %s is not a real directory", prefix)
		}
	}
	return nil
}

// ensureDirNoSymlinks creates relDir and returns the folders it had to make, outermost first.
func ensureDirNoSymlinks(root *os.Root, relDir string) ([]string, error) {
	var made []string
	if relDir == "" || relDir == "." {
		return nil, nil
	}
	prefix := ""
	for _, seg := range strings.Split(relDir, "/") {
		if seg == "" || seg == "." {
			continue
		}
		if prefix == "" {
			prefix = seg
		} else {
			prefix = prefix + "/" + seg
		}
		info, err := root.Lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			mkErr := root.Mkdir(prefix, 0o755)
			if mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
				return made, mkErr
			}
			if mkErr == nil {
				made = append(made, prefix)
			}
			continue
		}
		if err != nil {
			return made, err
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return made, fmt.Errorf("path component %s is not a real directory", prefix)
		}
	}
	return made, nil
}

func readRegularFileInRoot(root *os.Root, relPath string) ([]byte, error) {
	if err := checkNoSymlinkParents(root, path.Dir(relPath)); err != nil {
		return nil, err
	}
	info, err := root.Lstat(relPath)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", relPath)
	}
	f, err := root.Open(relPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

func checkFileInRoot(dstRoot *os.Root, relPath string, want []byte) writeOutcome {
	if err := checkNoSymlinkParents(dstRoot, path.Dir(relPath)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return writeOutcome{state: stateFail, detail: "missing destination file"}
		}
		return writeOutcome{state: stateFail, detail: fmt.Sprintf("read destination: %v", err)}
	}
	info, err := dstRoot.Lstat(relPath)
	if errors.Is(err, fs.ErrNotExist) {
		return writeOutcome{state: stateFail, detail: "missing destination file"}
	}
	if err != nil {
		return writeOutcome{state: stateFail, detail: fmt.Sprintf("read destination: %v", err)}
	}
	if !info.Mode().IsRegular() {
		return writeOutcome{state: stateFail, detail: "destination is not a regular file"}
	}
	f, err := dstRoot.Open(relPath)
	if err != nil {
		return writeOutcome{state: stateFail, detail: fmt.Sprintf("read destination: %v", err)}
	}
	have, rErr := io.ReadAll(f)
	_ = f.Close()
	if rErr != nil {
		return writeOutcome{state: stateFail, detail: fmt.Sprintf("read destination: %v", rErr)}
	}
	if !bytes.Equal(have, want) {
		return writeOutcome{state: stateFail, detail: "content differs from source"}
	}
	return writeOutcome{state: stateSame}
}

// copyTxn holds destination files written under temporary names until every one of them is written.
type copyTxn struct {
	root        *os.Root
	rootAbs     string
	evalRootAbs string
	staged      []stagedFile
	madeDirs    []string
	seq         int
	reserved    map[string]bool // every configured destination, folded by foldCase
}

type stagedFile struct {
	tmpRel string
	dstRel string
}

// stage writes data to a temporary file beside relPath.
func (t *copyTxn) stage(relPath string, data []byte, mode os.FileMode) error {
	parentRel := path.Dir(relPath)
	made, err := ensureDirNoSymlinks(t.root, parentRel)
	t.madeDirs = append(t.madeDirs, made...)
	if err != nil {
		return err
	}
	if info, lErr := t.root.Lstat(relPath); lErr == nil {
		if !info.Mode().IsRegular() {
			return fmt.Errorf("destination %s is not a regular file", relPath)
		}
	} else if !errors.Is(lErr, fs.ErrNotExist) {
		return lErr
	}

	// Verify resolved parent directory remains inside rootAbs before os.Chmod and os.Rename.
	parentAbs := filepath.Join(t.rootAbs, filepath.FromSlash(parentRel))
	evalParent, err := filepath.EvalSymlinks(parentAbs)
	if err != nil {
		return err
	}
	relFromRoot, err := filepath.Rel(t.evalRootAbs, evalParent)
	if err != nil || !filepath.IsLocal(relFromRoot) {
		return fmt.Errorf("destination parent %s escapes root", parentRel)
	}

	out, tmpRel, err := t.createTemp(relPath, mode)
	if err != nil {
		return err
	}
	t.staged = append(t.staged, stagedFile{tmpRel: tmpRel, dstRel: relPath})
	_, wErr := out.Write(data)
	if clErr := out.Close(); wErr == nil {
		wErr = clErr
	}
	if wErr != nil {
		return wErr
	}
	// Chmod after create, so that the umask does not narrow the mode.
	return os.Chmod(t.abs(tmpRel), mode)
}

// TempName returns the seq-th temporary name that this process tries for a file staged beside relPath.
// It does not hold the name of relPath, which may already be as long as a name can be.
func TempName(relPath string, seq int) string {
	return path.Join(path.Dir(relPath), fmt.Sprintf(".tk-%d-%d.tmp", os.Getpid(), seq))
}

// createTemp creates a new temporary file beside relPath. It passes over each name that is a configured
// destination or that exists on disk.
func (t *copyTxn) createTemp(relPath string, mode os.FileMode) (*os.File, string, error) {
	for {
		t.seq++
		tmpRel := TempName(relPath, t.seq)
		if t.reserved[foldCase(tmpRel)] {
			continue
		}
		out, err := t.root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
		if !errors.Is(err, fs.ErrExist) {
			return out, tmpRel, err
		}
	}
}

// rename moves one staged file over its destination.
func (t *copyTxn) rename(f stagedFile) error {
	return os.Rename(t.abs(f.tmpRel), t.abs(f.dstRel))
}

// discard removes the temporary files that were not renamed, and the folders that staging made and that
// are still empty.
func (t *copyTxn) discard() {
	for _, f := range t.staged {
		_ = t.root.Remove(f.tmpRel)
	}
	for i := len(t.madeDirs) - 1; i >= 0; i-- {
		_ = t.root.Remove(t.madeDirs[i])
	}
}

func (t *copyTxn) abs(rel string) string {
	return filepath.Join(t.rootAbs, filepath.FromSlash(rel))
}

func applyCopyReplacements(in []byte, reps []copyReplacement) []byte {
	out := in
	for _, r := range reps {
		out = bytes.ReplaceAll(out, r.resolved, r.replaceBytes)
	}
	return out
}
