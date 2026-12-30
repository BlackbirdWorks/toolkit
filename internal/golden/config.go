package golden

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

// config is the file that a repository keeps to describe its golden fixtures.
type config struct {
	// Manifest is the path of the manifest file.
	Manifest string `yaml:"manifest"`
	// Recorders is the directory that the recorder paths of the manifest are relative to.
	Recorders string `yaml:"recorders"`
	// Files are patterns of the tracked files that the manifest must name.
	Files []string `yaml:"files"`
	// Exclude are patterns of files among them that are no fixtures.
	Exclude []string `yaml:"exclude"`

	// The rest is read by drift and refresh.

	// RefFile holds the version that {ref} stands for when --ref is not given.
	RefFile string `yaml:"refFile"`
	// Ignore matches lines that are not compared.
	Ignore string `yaml:"ignore"`
	// Env are KEY=VALUE entries added to the environment of every step.
	Env []string `yaml:"env"`
	// Setup are steps that run before the commands; a failure ends the run.
	Setup []step `yaml:"setup"`
	// Commands are the recorders.
	Commands []command `yaml:"commands"`
}

type manifest struct {
	Entries []entry `yaml:"entries"`
}

// entry names fixtures: recorded by a program, or written by hand for a reason.
type entry struct {
	Path     string `yaml:"path"`
	Recorder string `yaml:"recorder"`
	Reason   string `yaml:"reason"`
}

// recorded reports whether a program records the fixtures of the entry.
func (e entry) recorded() bool { return !blank(e.Recorder) }

func blank(s string) bool { return strings.TrimSpace(s) == "" }

func loadConfig(path string) (config, error) {
	var cfg config
	if err := decodeFile(path, &cfg); err != nil {
		return cfg, err
	}
	switch {
	case cfg.Manifest == "":
		return cfg, fmt.Errorf("%s: manifest is not set", path)
	case len(cfg.Files) == 0:
		return cfg, fmt.Errorf("%s: files lists no pattern", path)
	}
	return cfg, nil
}

func loadManifest(path string) (manifest, error) {
	var m manifest
	if err := decodeFile(path, &m); err != nil {
		return m, err
	}
	for i, e := range m.Entries {
		if e.Path == "" {
			return m, fmt.Errorf("%s: entry %d has no path", path, i+1)
		}
		if e.recorded() != blank(e.Reason) {
			return m, fmt.Errorf("%s: entry %d (%s): want a recorder or a reason, not both", path, i+1, e.Path)
		}
	}
	return m, nil
}

// decodeFile reads one YAML (or JSON) document and refuses unknown fields.
func decodeFile(path string, into any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}

	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(into); err != nil {
		return fmt.Errorf("parse %s: %w", path, err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("parse %s: want one document", path)
	}
	return nil
}
