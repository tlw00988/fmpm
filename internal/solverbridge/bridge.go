package solverbridge

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/flp"
	"github.com/flmpst/fmpm/internal/repo"
	"github.com/flmpst/libsolver"
)

type RemoteRecord struct {
	Repo     string
	Name     string
	Arch     string
	Version  string
	SHA256   string
	Filename string
	FileSize int64
	Priority int
	Meta     flp.Meta
}

type Bridge struct {
	Cfg *config.Config
	DB  *db.DB
}

func New(cfg *config.Config, database *db.DB) *Bridge {
	return &Bridge{Cfg: cfg, DB: database}
}

func (b *Bridge) loadState() ([]libsolver.Package, []libsolver.Package, map[string]RemoteRecord, error) {
	installed, err := b.DB.ListInstalledPackages()
	if err != nil {
		return nil, nil, nil, err
	}

	repoPrio := make(map[string]int)
	if repos, err := b.Cfg.LoadRepos(); err == nil {
		for _, rc := range repos {
			repoPrio[rc.Name] = rc.Priority
		}
	}

	var localPkgs []libsolver.Package
	for _, p := range installed {
		var meta flp.Meta
		_ = json.Unmarshal([]byte(p.MetaJSON), &meta)
		sp := metaToSolverPkg(meta, p.Repository, repoPrio[p.Repository])
		sp.Name = p.Name
		sp.Architecture = p.Arch
		sp.Version = p.Version
		sp.Pinned = p.Pinned
		localPkgs = append(localPkgs, sp)
	}

	loaded, err := repo.LoadAllPackages(b.Cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	var remotePkgs []libsolver.Package
	remoteIndex := make(map[string]RemoteRecord)
	for _, lp := range loaded {
		rec := RemoteRecord{
			Repo: lp.Repo, Name: lp.Name, Arch: lp.Arch, Version: lp.Version,
			SHA256: lp.SHA256, Filename: lp.Filename, FileSize: lp.FileSize, Priority: lp.Priority, Meta: lp.Meta,
		}
		if p, ok := repoPrio[rec.Repo]; ok && p > 0 {
			rec.Priority = p
		}
		sp := metaToSolverPkg(rec.Meta, rec.Repo, rec.Priority)
		sp.Name = rec.Name
		sp.Architecture = rec.Arch
		sp.Version = rec.Version
		remotePkgs = append(remotePkgs, sp)

		key := fmt.Sprintf("%s@%s:%s#%s", rec.Name, rec.Arch, rec.Version, rec.Repo)
		remoteIndex[key] = rec
		plainKey := fmt.Sprintf("%s@%s:%s", rec.Name, rec.Arch, rec.Version)
		if prev, exists := remoteIndex[plainKey]; !exists || rec.Priority > prev.Priority {
			remoteIndex[plainKey] = rec
		}
	}
	return localPkgs, remotePkgs, remoteIndex, nil
}

// RemoteIndex returns all synced remote package records keyed like loadState.
func (b *Bridge) RemoteIndex() (map[string]RemoteRecord, error) {
	_, _, idx, err := b.loadState()
	return idx, err
}

func (b *Bridge) Resolve(targets []libsolver.Target, allowRemove, allowVendorChange bool) (libsolver.OutputData, map[string]RemoteRecord, error) {
	localPkgs, remotePkgs, remoteIndex, err := b.loadState()
	if err != nil {
		return libsolver.OutputData{}, nil, err
	}

	// Auto-upgrade semantics (Issue #20): if user runs `install <pkg>` on an already-installed pkg
	// that has a strictly newer remote version, promote action to UPGRADE.
	localByName := make(map[string]libsolver.Package)
	for _, lp := range localPkgs {
		localByName[lp.Name] = lp
		localByName[lp.Name+":"+lp.Architecture] = lp
	}
	normTargets := make([]libsolver.Target, 0, len(targets))
	for _, t := range targets {
		if t.Action == libsolver.ActionInstall {
			if lp, ok := localByName[t.Name]; ok {
				hasNewer := false
				for _, rp := range remotePkgs {
					if rp.Name == lp.Name && rp.Architecture == lp.Architecture && libsolver.CompareEVR(rp.Version, lp.Version) > 0 {
						hasNewer = true
						break
					}
				}
				if hasNewer {
					t.Action = libsolver.ActionUpgrade
				}
			}
		}
		normTargets = append(normTargets, t)
	}

	out := libsolver.Resolve(libsolver.InputData{
		Request: libsolver.Request{
			Targets:           normTargets,
			AllowRemove:       allowRemove,
			AllowVendorChange: allowVendorChange,
		},
		LocalDB:    localPkgs,
		RemoteRepo: remotePkgs,
	})
	return out, remoteIndex, nil
}

// ResolveUpgradeAll builds upgrade targets for all installed packages that have a newer remote candidate.
func (b *Bridge) ResolveUpgradeAll(onlyNames []string, allowRemove, allowVendorChange bool) (libsolver.OutputData, map[string]RemoteRecord, error) {
	localPkgs, remotePkgs, remoteIndex, err := b.loadState()
	if err != nil {
		return libsolver.OutputData{}, nil, err
	}
	filter := make(map[string]bool)
	for _, n := range onlyNames {
		filter[n] = true
	}

	var targets []libsolver.Target
	for _, lp := range localPkgs {
		if lp.Pinned {
			continue
		}
		if len(filter) > 0 && !filter[lp.Name] && !filter[lp.Name+":"+lp.Architecture] {
			continue
		}
		hasNewer := false
		for _, rp := range remotePkgs {
			if rp.Name == lp.Name && rp.Architecture == lp.Architecture && libsolver.CompareEVR(rp.Version, lp.Version) > 0 {
				hasNewer = true
				break
			}
		}
		if hasNewer {
			targets = append(targets, libsolver.Target{
				Name:   lp.Name + ":" + lp.Architecture,
				Action: libsolver.ActionUpgrade,
			})
		}
	}
	if len(targets) == 0 {
		return libsolver.OutputData{Status: "SUCCESS"}, remoteIndex, nil
	}

	out := libsolver.Resolve(libsolver.InputData{
		Request: libsolver.Request{
			Targets:           targets,
			AllowRemove:       allowRemove,
			AllowVendorChange: allowVendorChange,
		},
		LocalDB:    localPkgs,
		RemoteRepo: remotePkgs,
	})
	return out, remoteIndex, nil
}

// FindOrphans returns installed dependency-reason packages not required by any other installed package.
func (b *Bridge) FindOrphans() ([]db.InstalledPackage, error) {
	installed, err := b.DB.ListInstalledPackages()
	if err != nil {
		return nil, err
	}
	referenced := make(map[string]bool)
	for _, p := range installed {
		var meta flp.Meta
		_ = json.Unmarshal([]byte(p.MetaJSON), &meta)
		for _, rawDep := range meta.Depends {
			for _, alt := range strings.Split(rawDep, "|") {
				depName, _ := splitDepConstraint(strings.TrimSpace(alt))
				if depName != "" {
					referenced[depName] = true
				}
			}
		}
	}

	var orphans []db.InstalledPackage
	for _, p := range installed {
		if p.InstallReason != db.ReasonDependency || p.Pinned {
			continue
		}
		if !referenced[p.Name] {
			orphans = append(orphans, p)
		}
	}
	return orphans, nil
}

func metaToSolverPkg(m flp.Meta, repoName string, prio int) libsolver.Package {
	sp := libsolver.Package{
		Name:         m.Name,
		Version:      m.Version,
		Architecture: m.Arch,
		Repository:   repoName,
		RepoPriority: prio,
	}
	for _, rawDep := range m.Depends {
		rawDep = strings.TrimSpace(rawDep)
		if rawDep == "" {
			continue
		}
		var group libsolver.DependencyGroup
		for _, alt := range strings.Split(rawDep, "|") {
			name, constraint := splitDepConstraint(strings.TrimSpace(alt))
			if name != "" {
				group.Alternatives = append(group.Alternatives, libsolver.Dependency{
					Name:       name,
					Constraint: constraint,
				})
			}
		}
		if len(group.Alternatives) > 0 {
			sp.Dependencies = append(sp.Dependencies, group)
		}
	}
	if len(m.Conflicts) > 0 {
		sp.Conflicts = make(map[string]string)
		for _, rawConf := range m.Conflicts {
			name, constraint := splitDepConstraint(strings.TrimSpace(rawConf))
			if name != "" {
				sp.Conflicts[name] = constraint
			}
		}
	}
	return sp
}

func splitDepConstraint(s string) (name, constraint string) {
	for _, op := range []string{">=", "<=", "!=", "=", ">", "<"} {
		if idx := strings.Index(s, op); idx > 0 {
			return strings.TrimSpace(s[:idx]), strings.TrimSpace(s[idx:])
		}
	}
	return strings.TrimSpace(s), ""
}
