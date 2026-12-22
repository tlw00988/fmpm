package config

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

type Config struct {
	RootDir  string       `toml:"-"`
	CacheDir string       `toml:"cache_dir"`
	Download DownloadConf `toml:"download"`
}

type DownloadConf struct {
	Concurrency int    `toml:"concurrency"`
	TimeoutSec  int    `toml:"timeout_sec"`
	Proxy       string `toml:"proxy"`
}

type RepoConfig struct {
	Name     string
	Priority int
	Enabled  bool
	Arches   []string
	Mirrors  []string
}

func Default(rootDir string) *Config {
	if rootDir == "" {
		if env := os.Getenv("FMPM_ROOT"); env != "" {
			rootDir = env
		} else {
			rootDir = "/"
		}
	}
	return &Config{
		RootDir:  rootDir,
		CacheDir: filepath.Join(rootDir, "var", "cache", "fmpm"),
		Download: DownloadConf{Concurrency: 4, TimeoutSec: 30},
	}
}

func Load(rootDir string) (*Config, error) {
	cfg := Default(rootDir)
	confPath := filepath.Join(cfg.RootDir, "etc", "fmpm", "fmpm.conf")
	data, err := os.ReadFile(confPath)
	if err != nil {
		if os.IsNotExist(err) {
			return cfg, nil
		}
		return nil, err
	}
	if _, err := toml.Decode(string(data), cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", confPath, err)
	}
	cfg.RootDir = rootDir
	if cfg.CacheDir == "" {
		cfg.CacheDir = filepath.Join(cfg.RootDir, "var", "cache", "fmpm")
	}
	if cfg.Download.Concurrency <= 0 {
		cfg.Download.Concurrency = 4
	}
	if cfg.Download.TimeoutSec <= 0 {
		cfg.Download.TimeoutSec = 30
	}
	return cfg, nil
}

func (c *Config) DBPath() string {
	return filepath.Join(c.RootDir, "var", "lib", "fmpm", "packages.db")
}

// InfoDir stores per-package list/conffiles/sha256s and lifecycle hooks.
func (c *Config) InfoDir() string {
	return filepath.Join(c.RootDir, "var", "lib", "fmpm", "info")
}

// RepoListsDir stores the downloaded v1 repository indexes as JSON files.
func (c *Config) RepoListsDir() string {
	return filepath.Join(c.RootDir, "var", "lib", "fmpm", "lists")
}

// HistoryLogPath stores transaction and file-release history as JSON lines.
func (c *Config) HistoryLogPath() string {
	return filepath.Join(c.RootDir, "var", "lib", "fmpm", "history.log")
}

// PendingTriggersPath stores the pending trigger queue, one name per line.
func (c *Config) PendingTriggersPath() string {
	return filepath.Join(c.RootDir, "var", "lib", "fmpm", "pending_triggers")
}

func (c *Config) LockPath() string {
	return filepath.Join(c.RootDir, "var", "lib", "fmpm", "fmpm.lock")
}

func (c *Config) JournalPath() string {
	return filepath.Join(c.RootDir, "var", "lib", "fmpm", "journal.json")
}

func (c *Config) TriggersDir() string {
	return filepath.Join(c.RootDir, "usr", "lib", "fmpm", "triggers")
}

// SourcesListPath is the v1-style sources.list path.
func (c *Config) SourcesListPath() string {
	return filepath.Join(c.RootDir, "etc", "fmpm", "sources.list")
}

// KeyringsDir is the v1-style OpenPGP keyring directory.
func (c *Config) KeyringsDir() string {
	return filepath.Join(c.RootDir, "etc", "fmpm", "keyrings")
}

// IsCustomRoot reports whether fmpm is targeting a chroot / empty-root directory instead of live "/".
func (c *Config) IsCustomRoot() bool {
	cleaned := filepath.Clean(c.RootDir)
	return cleaned != "/" && cleaned != ""
}

// LoadRepos reads the v1-style sources.list. Each non-comment line is
// "<base-url> <source-name>"; the index lives at
// <base-url>/packages/<source-name>/<arch>/Packages.xz.
func (c *Config) LoadRepos() ([]RepoConfig, error) {
	f, err := os.Open(c.SourcesListPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var repos []RepoConfig
	seen := make(map[string]bool)
	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 || seen[fields[1]] {
			continue
		}
		seen[fields[1]] = true
		priority := 50 - len(repos)
		if priority < 1 {
			priority = 1
		}
		repos = append(repos, RepoConfig{
			Name:     fields[1],
			Priority: priority,
			Enabled:  true,
			Arches:   c.v1Arches(),
			Mirrors:  []string{fields[0]},
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	sort.SliceStable(repos, func(i, j int) bool {
		if repos[i].Priority != repos[j].Priority {
			return repos[i].Priority > repos[j].Priority
		}
		return repos[i].Name < repos[j].Name
	})
	return repos, nil
}

// v1Arches reads the v1 architecture list (/var/lib/fmpm/architectures).
// The v1 client defaults to x86_64 when that file is absent.
func (c *Config) v1Arches() []string {
	path := filepath.Join(c.RootDir, "var", "lib", "fmpm", "architectures")
	raw, err := os.ReadFile(path)
	if err == nil {
		var arches []string
		if json.Unmarshal(raw, &arches) == nil && len(arches) > 0 {
			return arches
		}
	}
	return []string{"x86_64"}
}
