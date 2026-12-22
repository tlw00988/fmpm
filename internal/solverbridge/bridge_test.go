package solverbridge

import (
	"testing"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/flp"
	"github.com/flmpst/fmpm/internal/repo"
	"github.com/flmpst/libsolver"
)

func seedRepoPkg(t *testing.T, cfg *config.Config, repoName string, prio int, meta flp.Meta) {
	t.Helper()
	rf, err := repo.LoadRepoIndex(cfg, repoName)
	if err != nil {
		t.Fatal(err)
	}
	if rf == nil {
		rf = &repo.RepoFile{Name: repoName}
	}
	rf.Priority = prio
	rf.URI = "http://local"
	rf.Packages = append(rf.Packages, repo.PackageIndexEntry{
		Meta: meta, Filename: meta.Name + "_" + meta.Version + ".flp", SHA256: "deadbeef",
	})
	if err := repo.SaveRepoFile(cfg, rf); err != nil {
		t.Fatal(err)
	}
}

func TestBridgeDeepGraphCycleOrderAndRepoPriority(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default(tmp)
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	// Seed a mini deep chain with a cycle (dbus <-> systemd-libs) + dual-repo priority
	seedRepoPkg(t, cfg, "core", 100, flp.Meta{Name: "glibc", Version: "2.44", Arch: "x86_64"})
	seedRepoPkg(t, cfg, "core", 100, flp.Meta{Name: "dbus", Version: "1.16", Arch: "x86_64", Depends: []string{"glibc>=2.44", "systemd-libs>=256"}})
	seedRepoPkg(t, cfg, "core", 100, flp.Meta{Name: "systemd-libs", Version: "257", Arch: "x86_64", Depends: []string{"glibc>=2.44", "dbus>=1.14"}})
	seedRepoPkg(t, cfg, "core", 100, flp.Meta{Name: "qt6-base", Version: "6.8", Arch: "x86_64", Depends: []string{"dbus>=1.16", "openssl>=3.4"}})
	seedRepoPkg(t, cfg, "core", 100, flp.Meta{Name: "plasma", Version: "6.3", Arch: "x86_64", Depends: []string{"qt6-base>=6.8"}})
	seedRepoPkg(t, cfg, "core", 100, flp.Meta{Name: "openssl", Version: "3.4.0", Arch: "x86_64", Depends: []string{"glibc>=2.44"}})
	seedRepoPkg(t, cfg, "thirdparty", 50, flp.Meta{Name: "openssl", Version: "3.5.0", Arch: "x86_64", Depends: []string{"glibc>=2.44"}})

	bridge := New(cfg, database)
	out, _, err := bridge.Resolve([]libsolver.Target{{Name: "plasma", Action: libsolver.ActionInstall}}, false, false)
	if err != nil {
		t.Fatalf("Resolve error: %v", err)
	}
	if out.Status != "SUCCESS" {
		t.Fatalf("expected SUCCESS, got %+v", out.ConflictReport)
	}
	pos := make(map[string]int)
	var opensslVer, opensslRepo string
	for i, rec := range out.TransactionPlan {
		pos[rec.PackageName] = i
		if rec.PackageName == "openssl" {
			opensslVer = rec.NewVersion
			opensslRepo = rec.Repository
		}
	}
	if opensslVer != "3.4.0" || opensslRepo != "core" {
		t.Fatalf("expected core openssl 3.4.0 (prio 100), got %s from %s", opensslVer, opensslRepo)
	}
	if !(pos["glibc"] < pos["dbus"] && pos["dbus"] < pos["qt6-base"] && pos["qt6-base"] < pos["plasma"]) {
		t.Fatalf("topological order broken: %+v", pos)
	}
}
