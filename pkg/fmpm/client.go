package fmpm

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/repo"
	"github.com/flmpst/fmpm/internal/solverbridge"
	"github.com/flmpst/fmpm/internal/tx"
	"github.com/flmpst/libsolver"
)

// RepoPackage is the public read-only view of a package in synced repositories.
type RepoPackage struct {
	Name         string `json:"name"`
	Version      string `json:"version"`
	Architecture string `json:"architecture"`
	Description  string `json:"description"`
	Repository   string `json:"repository"`
}

// RepoSummary is the public read-only view of a configured repository.
type RepoSummary struct {
	Name     string `json:"name"`
	URL      string `json:"url"`
	Priority int    `json:"priority"`
}

// Client provides a clean, zero-CGO public Go API for sysmanager and other Go services.
// Callers never touch fmpm.db or internal paths directly.
type Client struct {
	Cfg    *config.Config
	DB     *db.DB
	Engine *tx.Engine
}

func Open(rootDir string) (*Client, error) {
	cfg, err := config.Load(rootDir)
	if err != nil {
		return nil, err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, err
	}
	return &Client{
		Cfg:    cfg,
		DB:     database,
		Engine: tx.NewEngine(cfg, database),
	}, nil
}

func (c *Client) Close() error {
	if c == nil || c.DB == nil {
		return nil
	}
	return c.DB.Close()
}

func (c *Client) PackageInfo(name string) (*RepoPackage, error) {
	if name == "" {
		return nil, fmt.Errorf("fmpm: package name is empty")
	}
	loaded, err := repo.LoadAllPackages(c.Cfg)
	if err != nil {
		return nil, err
	}
	var best *repo.LoadedPackage
	for i := range loaded {
		lp := &loaded[i]
		if lp.Name != name {
			continue
		}
		if best == nil || libsolver.CompareEVR(lp.Version, best.Version) > 0 ||
			(libsolver.CompareEVR(lp.Version, best.Version) == 0 && lp.Priority > best.Priority) {
			best = lp
		}
	}
	if best == nil {
		return nil, fmt.Errorf("fmpm: package %s not found", name)
	}
	return &RepoPackage{
		Name: best.Name, Version: best.Version, Architecture: best.Arch,
		Description: best.Meta.Description, Repository: best.Repo,
	}, nil
}

func (c *Client) SearchPackages(query string) ([]RepoPackage, error) {
	if query == "" {
		return []RepoPackage{}, nil
	}
	loaded, err := repo.LoadAllPackages(c.Cfg)
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(query)
	var result []RepoPackage
	for _, lp := range loaded {
		if strings.Contains(strings.ToLower(lp.Name), q) || strings.Contains(strings.ToLower(lp.Meta.Description), q) {
			result = append(result, RepoPackage{
				Name: lp.Name, Version: lp.Version, Architecture: lp.Arch,
				Description: lp.Meta.Description, Repository: lp.Repo,
			})
		}
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Name != result[j].Name {
			return result[i].Name < result[j].Name
		}
		if c := libsolver.CompareEVR(result[i].Version, result[j].Version); c != 0 {
			return c > 0
		}
		return result[i].Repository < result[j].Repository
	})
	if len(result) > 50 {
		result = result[:50]
	}
	if result == nil {
		result = []RepoPackage{}
	}
	return result, nil
}

func (c *Client) ListKnownPackageNames() ([]string, error) {
	loaded, err := repo.LoadAllPackages(c.Cfg)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	var names []string
	for _, lp := range loaded {
		if !seen[lp.Name] {
			seen[lp.Name] = true
			names = append(names, lp.Name)
		}
	}
	sort.Strings(names)
	return names, nil
}

func (c *Client) RepoList() ([]RepoSummary, error) {
	repos, err := c.Cfg.LoadRepos()
	if err != nil {
		return nil, err
	}
	out := make([]RepoSummary, 0, len(repos))
	for _, rc := range repos {
		if !rc.Enabled {
			continue
		}
		u := ""
		if len(rc.Mirrors) > 0 {
			u = rc.Mirrors[0]
		}
		out = append(out, RepoSummary{
			Name:     rc.Name,
			URL:      u,
			Priority: rc.Priority,
		})
	}
	return out, nil
}

func (c *Client) RepoAdd(name, url string, priority int) error {
	if name == "" || url == "" {
		return fmt.Errorf("fmpm: repo name and url are required")
	}
	_ = priority // ordering is defined by the position of lines in sources.list
	lines, err := c.readSourcesLines()
	if err != nil {
		return err
	}
	lines = removeSourceLine(lines, name)
	lines = append(lines, url+" "+name)
	return c.writeSourcesLines(lines)
}

func (c *Client) RepoRemove(name string) error {
	lines, err := c.readSourcesLines()
	if err != nil {
		return err
	}
	filtered := removeSourceLine(lines, name)
	if len(filtered) == len(lines) {
		return fmt.Errorf("fmpm: repo %s not found", name)
	}
	return c.writeSourcesLines(filtered)
}

func (c *Client) readSourcesLines() ([]string, error) {
	raw, err := os.ReadFile(c.Cfg.SourcesListPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	return strings.Split(strings.TrimRight(string(raw), "\n"), "\n"), nil
}

func (c *Client) writeSourcesLines(lines []string) error {
	path := c.Cfg.SourcesListPath()
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	content := strings.Join(lines, "\n")
	if content != "" {
		content += "\n"
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func removeSourceLine(lines []string, name string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			out = append(out, line)
			continue
		}
		fields := strings.Fields(trimmed)
		if len(fields) >= 2 && fields[1] == name {
			continue
		}
		out = append(out, line)
	}
	return out
}

func (c *Client) SyncAllRepos() error {
	repos, err := c.Cfg.LoadRepos()
	if err != nil {
		return err
	}
	for _, rc := range repos {
		if err := repo.SyncRepo(c.Cfg, rc); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) InstallLocal(paths []string, opts tx.InstallOptions) ([]string, error) {
	return c.Engine.InstallLocalArchives(paths, opts)
}

func (c *Client) Recover() (string, error) {
	return c.Engine.Recover()
}

func (c *Client) HasInterruptedJournal() bool {
	_, err := os.Stat(c.Cfg.JournalPath())
	return err == nil
}

// InstalledPackage is the public read-only view of an installed package in fmpm.db.
type InstalledPackage = db.InstalledPackage

// ListInstalled returns all currently installed packages across all architectures.
func (c *Client) ListInstalled() ([]InstalledPackage, error) {
	return c.DB.ListInstalledPackages()
}

// PlanAction runs the libsolver CDCL SAT solver for a single action ("INSTALL", "UPGRADE", "REMOVE")
// and returns the full transitive transaction plan without mutating disk or database state.
func (c *Client) PlanAction(action, target string) (*libsolver.OutputData, error) {
	bridge := solverbridge.New(c.Cfg, c.DB)
	targets := []libsolver.Target{{Name: target, Action: strings.ToUpper(action)}}
	out, _, err := bridge.Resolve(targets, false, false)
	if err != nil {
		return nil, err
	}
	return &out, nil
}
