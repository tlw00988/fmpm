package main

import (
	"testing"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/flp"
	"github.com/flmpst/fmpm/internal/repo"
)

func TestBuildPackageListStatuses(t *testing.T) {
	cfg := config.Default(t.TempDir())
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()

	rows := []struct {
		name, version, status string
		reason                int
	}{
		{"manualpkg", "1.0", "installed", db.ReasonManual},
		{"autopkg", "1.0", "installed", db.ReasonDependency},
		{"configpkg", "1.0", "config-files", db.ReasonManual},
	}
	for _, r := range rows {
		if _, err := database.Conn().Exec(`
			INSERT INTO packages(name, arch, version, status, install_reason, pinned, install_size, install_time, repository, meta_json)
			VALUES(?, 'x86_64', ?, ?, ?, 0, 0, 0, '', '{}')
		`, r.name, r.version, r.status, r.reason); err != nil {
			t.Fatal(err)
		}
	}
	rf := &repo.RepoFile{
		Name: "main", Priority: 50,
		Packages: []repo.PackageIndexEntry{
			{Meta: flp.Meta{Name: "remoteonly", Version: "2.0", Arch: "x86_64"}, Filename: "remoteonly_2.0.flp", SHA256: "aa"},
			{Meta: flp.Meta{Name: "manualpkg", Version: "2.0", Arch: "x86_64"}, Filename: "manualpkg_2.0.flp", SHA256: "bb"},
		},
	}
	if err := repo.SaveRepoFile(cfg, rf); err != nil {
		t.Fatal(err)
	}

	entries, err := buildPackageList(cfg, database)
	if err != nil {
		t.Fatal(err)
	}
	byName := make(map[string]listEntry)
	for _, e := range entries {
		byName[e.Name] = e
	}
	if len(entries) != 4 {
		t.Fatalf("expected 4 unique packages, got %d: %+v", len(entries), entries)
	}
	if byName["manualpkg"].Status != "installed" || !byName["manualpkg"].Manual || byName["manualpkg"].Version != "1.0" {
		t.Fatalf("manual package entry wrong: %+v", byName["manualpkg"])
	}
	if byName["autopkg"].Status != "installed" || byName["autopkg"].Manual {
		t.Fatalf("auto package entry wrong: %+v", byName["autopkg"])
	}
	if byName["configpkg"].Status != "config-files" {
		t.Fatalf("config residual entry wrong: %+v", byName["configpkg"])
	}
	if byName["remoteonly"].Status != "not-installed" || byName["remoteonly"].Version != "2.0" {
		t.Fatalf("remote-only entry wrong: %+v", byName["remoteonly"])
	}
	if got := listStatusText(byName["remoteonly"]); got != "未安装" {
		t.Fatalf("not-installed label = %q", got)
	}
	if got := listStatusText(byName["autopkg"]); got != "已安装，自动" {
		t.Fatalf("auto label = %q", got)
	}
	if got := listStatusText(byName["configpkg"]); got != "配置文件残留，手动" {
		t.Fatalf("config-files label = %q", got)
	}
}
