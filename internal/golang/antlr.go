package golang

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/blackbirdworks/toolkit/internal/proc"
	"github.com/blackbirdworks/toolkit/internal/runtime"
)

// AntlrGenCmd downloads a SHA-256-verified ANTLR jar, runs it inside a pinned Docker image,
// strips the unreachable Go goto line, and formats generated Go files with gofmt.
type AntlrGenCmd struct {
	Grammar   string   `arg:"" help:"Path to .g4 grammar file."`
	Version   string   `help:"ANTLR version (e.g. 4.13.2)." name:"antlr-version" required:""`
	SHA256    string   `help:"Expected hex SHA-256 checksum of the ANTLR complete jar." name:"sha256" required:""`
	Image     string   `help:"Pinned Java Docker image reference." name:"image" required:""`
	JarDir    string   `help:"Directory to cache the downloaded ANTLR jar." name:"jar-dir" required:""`
	JarURL    string   `help:"Override download URL (defaults to Maven Central)." name:"jar-url"`
	StripFile string   `help:"Generated parser file to strip unreachable goto lines from." name:"strip-file"`
	StripLine string   `default:"goto errorExit // Trick to prevent compiler error if the label is not used" help:"Exact line text to strip." name:"strip-line"`
	Format    []string `help:"Generated Go files to run gofmt on." name:"format"`
	Docker    string   `default:"docker" env:"TOOLKIT_DOCKER" help:"Docker executable." name:"docker"`
	GoCmd     string   `default:"go" env:"GOCMD" help:"Go executable used to locate gofmt." name:"go-cmd"`
}

// Run ensures the verified jar is cached, generates parser code via Docker, strips dummy gotos, and formats.
func (c *AntlrGenCmd) Run(rt *runtime.Runtime) error {
	absGrammar, err := filepath.Abs(c.Grammar)
	if err != nil {
		return err
	}
	parserDir := filepath.Dir(absGrammar)
	grammarBase := filepath.Base(absGrammar)
	jarDir, err := filepath.Abs(c.JarDir)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(jarDir, 0o750); err != nil {
		return fmt.Errorf("create jar dir %s: %w", jarDir, err)
	}
	jarName := fmt.Sprintf("antlr4-%s-complete.jar", c.Version)
	jarPath := filepath.Join(jarDir, jarName)
	jarURL := c.JarURL
	if jarURL == "" {
		jarURL = fmt.Sprintf("https://repo1.maven.org/maven2/org/antlr/antlr4/%s/%s", c.Version, jarName)
	}
	wantSHA := strings.ToLower(strings.TrimSpace(c.SHA256))
	if err := ensureVerifiedJar(rt, jarPath, jarURL, wantSHA); err != nil {
		return err
	}

	dockerBin := c.Docker
	if dockerBin == "" {
		dockerBin = "docker"
	}
	uid := os.Getuid()
	gid := os.Getgid()
	args := []string{"run", "--rm"}
	if uid >= 0 && gid >= 0 {
		args = append(args, "-u", fmt.Sprintf("%d:%d", uid, gid))
	}
	args = append(args,
		"-v", parserDir+":/work",
		"-v", jarDir+":/antlr:ro",
		"-w", "/work",
		c.Image,
		"java", "-jar", "/antlr/"+jarName,
		"-Dlanguage=Go", "-visitor", "-no-listener", grammarBase, "-o", "./",
	)
	cmd := proc.Command(rt.Ctx, dockerBin, args...)
	cmd.Stdout = rt.Stdout
	cmd.Stderr = rt.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("run antlr in docker: %w", err)
	}

	if c.StripFile != "" && c.StripLine != "" {
		target := c.StripFile
		if !filepath.IsAbs(target) {
			target = filepath.Join(parserDir, target)
		}
		if err := stripExactLine(target, c.StripLine); err != nil {
			return err
		}
	}

	if len(c.Format) > 0 {
		gofmtArgs := make([]string, 0, len(c.Format)+1)
		gofmtArgs = append(gofmtArgs, "-w")
		for _, f := range c.Format {
			if filepath.IsAbs(f) {
				gofmtArgs = append(gofmtArgs, f)
			} else {
				gofmtArgs = append(gofmtArgs, filepath.Join(parserDir, f))
			}
		}
		goRootOut, err := proc.Command(rt.Ctx, goOrDefault(c.GoCmd), "env", "GOROOT").Output()
		if err != nil {
			return fmt.Errorf("resolve GOROOT: %w", err)
		}
		gofmtBin := filepath.Join(strings.TrimSpace(string(goRootOut)), "bin", "gofmt")
		if err := proc.Command(rt.Ctx, gofmtBin, gofmtArgs...).Run(); err != nil {
			return fmt.Errorf("gofmt generated files: %w", err)
		}
	}
	return nil
}

func ensureVerifiedJar(rt *runtime.Runtime, jarPath, jarURL, wantSHA string) error {
	if fileSHA256Match(jarPath, wantSHA) {
		return nil
	}
	if _, err := os.Stat(jarPath); err == nil {
		_, _ = fmt.Fprintf(rt.Stderr, "cached %s does not match SHA-256; re-downloading\n", jarPath)
	}
	client := &http.Client{Timeout: 2 * time.Minute}
	req, err := http.NewRequestWithContext(rt.Ctx, http.MethodGet, jarURL, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("download %s: %w", jarURL, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download %s: HTTP %d", jarURL, resp.StatusCode)
	}
	tmp, err := os.CreateTemp(filepath.Dir(jarPath), filepath.Base(jarPath)+".*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	h := sha256.New()
	if _, err := io.Copy(io.MultiWriter(tmp, h), resp.Body); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp jar: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	gotSHA := hex.EncodeToString(h.Sum(nil))
	if gotSHA != wantSHA {
		return fmt.Errorf("%s SHA-256 mismatch: got %s want %s", jarURL, gotSHA, wantSHA)
	}
	if err := os.Rename(tmpPath, jarPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func fileSHA256Match(path, wantSHA string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false
	}
	return hex.EncodeToString(h.Sum(nil)) == wantSHA
}

func stripExactLine(path, needle string) error {
	dir := filepath.Dir(path)
	base := filepath.Base(path)
	root, err := os.OpenRoot(dir)
	if err != nil {
		return fmt.Errorf("open %s: %w", dir, err)
	}
	defer func() { _ = root.Close() }()
	in, err := root.Open(base)
	if err != nil {
		return fmt.Errorf("read %s: %w", path, err)
	}
	data, readErr := io.ReadAll(in)
	_ = in.Close()
	if readErr != nil {
		return fmt.Errorf("read %s: %w", path, readErr)
	}
	lines := strings.Split(string(data), "\n")
	kept := make([]string, 0, len(lines))
	removed := 0
	trimmedNeedle := strings.TrimSpace(needle)
	for _, line := range lines {
		if strings.TrimSpace(line) == trimmedNeedle {
			removed++
			continue
		}
		kept = append(kept, line)
	}
	if removed == 0 {
		return fmt.Errorf("strip pattern not found in %s", path)
	}
	out, err := root.OpenFile(base, os.O_WRONLY|os.O_TRUNC|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("open %s for write: %w", path, err)
	}
	_, wErr := out.Write([]byte(strings.Join(kept, "\n")))
	cErr := out.Close()
	if wErr != nil {
		return wErr
	}
	return cErr
}
