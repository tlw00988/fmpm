package repo

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/flmpst/fmpm/internal/config"
)

// RepoFile is the on-disk JSON representation of one synced v1 repository.
type RepoFile struct {
	Name     string              `json:"name"`
	URI      string              `json:"uri"`
	Priority int                 `json:"priority"`
	SyncedAt int64               `json:"synced_at"`
	Packages []PackageIndexEntry `json:"packages"`
}

// LoadedPackage associates a package index entry with its repository.
type LoadedPackage struct {
	Repo     string
	Priority int
	PackageIndexEntry
}

func repoFilePath(cfg *config.Config, name string) string {
	return filepath.Join(cfg.RepoListsDir(), name+".json")
}

// PackagesIndexPath is the local raw Packages.xz path for a repository/architecture.
func PackagesIndexPath(cfg *config.Config, repoName, arch string) string {
	return filepath.Join(cfg.RepoListsDir(), repoName, arch, "Packages.xz")
}

// SaveRawPackagesIndex stores the raw downloaded Packages.xz for hash reuse.
func SaveRawPackagesIndex(cfg *config.Config, repoName, arch string, raw []byte) error {
	path := PackagesIndexPath(cfg, repoName, arch)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0644); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// LoadRepoIndex loads one repository index file.
func LoadRepoIndex(cfg *config.Config, name string) (*RepoFile, error) {
	raw, err := os.ReadFile(repoFilePath(cfg, name))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var rf RepoFile
	if err := json.Unmarshal(raw, &rf); err != nil {
		return nil, fmt.Errorf("parse repo index %s: %w", name, err)
	}
	return &rf, nil
}

// LoadAllRepoIndexes loads every synced repository index.
func LoadAllRepoIndexes(cfg *config.Config) ([]RepoFile, error) {
	entries, err := os.ReadDir(cfg.RepoListsDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []RepoFile
	for _, e := range entries {
		if e.IsDir() || filepath.Ext(e.Name()) != ".json" {
			continue
		}
		name := filepath.Base(e.Name())
		rf, err := LoadRepoIndex(cfg, name[:len(name)-len(".json")])
		if err != nil {
			return nil, err
		}
		if rf != nil {
			out = append(out, *rf)
		}
	}
	return out, nil
}

// LoadAllPackages returns package index entries from all repositories.
func LoadAllPackages(cfg *config.Config) ([]LoadedPackage, error) {
	repos, err := LoadAllRepoIndexes(cfg)
	if err != nil {
		return nil, err
	}
	var out []LoadedPackage
	for _, rf := range repos {
		for _, p := range rf.Packages {
			out = append(out, LoadedPackage{Repo: rf.Name, Priority: rf.Priority, PackageIndexEntry: p})
		}
	}
	return out, nil
}

// SaveRepoIndex updates one architecture's package entries in a repository index.
func SaveRepoIndex(cfg *config.Config, rc config.RepoConfig, arch, mirror string, pkgs []PackageIndexEntry) error {
	rf, err := LoadRepoIndex(cfg, rc.Name)
	if err != nil {
		return err
	}
	if rf == nil {
		rf = &RepoFile{Name: rc.Name}
	}
	kept := make([]PackageIndexEntry, 0, len(rf.Packages)+len(pkgs))
	for _, p := range rf.Packages {
		if p.Arch != arch {
			kept = append(kept, p)
		}
	}
	kept = append(kept, pkgs...)
	rf.Name = rc.Name
	rf.URI = mirror
	rf.Priority = rc.Priority
	rf.SyncedAt = time.Now().Unix()
	rf.Packages = kept
	return SaveRepoFile(cfg, rf)
}

// SaveRepoFile writes a complete repository index file.
func SaveRepoFile(cfg *config.Config, rf *RepoFile) error {
	raw, err := json.MarshalIndent(rf, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.RepoListsDir(), 0755); err != nil {
		return err
	}
	path := repoFilePath(cfg, rf.Name)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0644); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}
