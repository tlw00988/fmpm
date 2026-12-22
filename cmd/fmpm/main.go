package main

import (
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/i18n"
	"github.com/flmpst/fmpm/internal/pkgfs"
	"github.com/flmpst/fmpm/internal/repo"
	"github.com/flmpst/fmpm/internal/triggers"
	"github.com/flmpst/fmpm/internal/tx"
	"github.com/flmpst/libsolver"
)

const version = "2.0.0"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(1)
	}

	// Parse global --root if provided before subcommand
	rootDir := ""
	args := os.Args[1:]
	if len(args) >= 2 && (args[0] == "--root" || args[0] == "-r") {
		rootDir = args[1]
		args = args[2:]
	} else if len(args) >= 1 && strings.HasPrefix(args[0], "--root=") {
		rootDir = strings.TrimPrefix(args[0], "--root=")
		args = args[1:]
	}
	if len(args) == 0 {
		usage()
		os.Exit(1)
	}

	cmd := args[0]
	rest := args[1:]

	switch cmd {
	case "install", "in":
		os.Exit(cmdInstall(rootDir, rest))
	case "install-local":
		os.Exit(cmdInstallLocal(rootDir, rest))
	case "download":
		os.Exit(cmdDownload(rootDir, rest))
	case "reinstall":
		os.Exit(cmdReinstall(rootDir, rest))
	case "clean":
		os.Exit(cmdClean(rootDir, rest))
	case "verify":
		os.Exit(cmdVerify(rootDir, rest))
	case "show":
		os.Exit(cmdShow(rootDir, rest))
	case "check":
		os.Exit(cmdCheck(rootDir, rest))
	case "upgrade", "up":
		os.Exit(cmdUpgrade(rootDir, rest))
	case "remove", "rm":
		os.Exit(cmdRemove(rootDir, rest))
	case "purge":
		os.Exit(cmdPurge(rootDir, rest))
	case "autoremove":
		os.Exit(cmdAutoremove(rootDir, rest))
	case "search", "se":
		os.Exit(cmdSearch(rootDir, rest))
	case "info", "if":
		os.Exit(cmdInfo(rootDir, rest))
	case "list", "ls":
		os.Exit(cmdList(rootDir))
	case "owns":
		os.Exit(cmdOwns(rootDir, rest))
	case "hold", "pin":
		os.Exit(cmdPin(rootDir, rest, true))
	case "unhold", "unpin":
		os.Exit(cmdPin(rootDir, rest, false))
	case "update", "ref", "refresh":
		os.Exit(cmdUpdate(rootDir))
	case "recovery":
		os.Exit(cmdRecovery(rootDir))
	case "triggers":
		os.Exit(cmdTriggers(rootDir, rest))
	case "trigger-run":
		os.Exit(cmdTriggerRun(rootDir, rest))
	case "history":
		os.Exit(cmdHistory(rootDir))
	case "version", "-v", "--version":
		fmt.Println(i18n.T("app.banner", version))
	case "help", "-h", "--help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", cmd)
		usage()
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `%s

Usage:
  fmpm [--root <dir>] <command> [options] [args]

Commands:
  install, in         Resolve, download & install packages (or local .flp files)
  upgrade, up         Upgrade installed packages from synced repositories
  remove, rm          Remove packages and dependent cascade safely
  purge               Remove packages and delete residual config files
  autoremove          Remove orphaned dependency packages
  search, se          Search synced repositories
  info, if            Show package details from synced repositories
  show                Show detailed package information
  install-local       Install local .flp v1 package(s) directly
  download            Download packages without installing
  reinstall           Reinstall currently installed package versions
  clean               Clear the downloaded package cache
  verify              Verify installed files and SHA-256 digests
  check               Check dependency consistency of installed packages
  list, ls            List all packages and their statuses
  owns <path>         Query which package(s) own a file
  hold / unhold       Pin or unpin a package version (aliases: pin / unpin)
  update, ref         Sync enabled v1 repositories (Packages.xz + OpenPGP)
  recovery            Recover from an interrupted transaction journal
  triggers            List or run pending system path triggers
  trigger-run         Manually run package trigger hooks by trigger name
  history             Show transaction history
  version             Show version
`, i18n.T("app.banner", version))
}

func openEnv(rootDir string) (*config.Config, *db.DB, error) {
	cfg, err := config.Load(rootDir)
	if err != nil {
		return nil, nil, err
	}
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil, nil, err
	}
	return cfg, database, nil
}

func cmdInstallLocal(rootDir string, args []string) int {
	fs := flag.NewFlagSet("install-local", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory (empty-root / chroot support)")
	overwrite := fs.Bool("overwrite", false, "Overwrite untracked files on disk")
	dbOnly := fs.Bool("db-only", false, "Record package in DB without writing files (MLFS bootstrap)")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm install-local [options] <pkg.flp>...")
		return 1
	}

	cfg, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	eng := tx.NewEngine(cfg, database)
	bar, progressFn := newTxProgress("安装本地软件包")
	notices, err := eng.InstallLocalArchives(fs.Args(), tx.InstallOptions{
		Overwrite: *overwrite,
		DBOnly:    *dbOnly,
		Manual:    true,
		Progress:  progressFn,
	})
	bar.Done()
	if err != nil {
		fmt.Fprintf(os.Stderr, "transaction failed: %v\n", err)
		return 1
	}

	for _, n := range notices {
		fmt.Println(n)
	}
	fmt.Println(i18n.T("tx.done"))
	return 0
}

type listEntry struct {
	Name       string
	Arch       string
	Version    string
	Status     string // installed | config-files | not-installed
	Manual     bool
	Pinned     bool
	Repository string
}

func buildPackageList(cfg *config.Config, database *db.DB) ([]listEntry, error) {
	installed, err := database.ListPackages()
	if err != nil {
		return nil, err
	}
	remote, err := repo.LoadAllPackages(cfg)
	if err != nil {
		return nil, err
	}

	entries := make(map[string]listEntry)
	for _, p := range installed {
		key := p.Name + "@" + p.Arch
		entries[key] = listEntry{
			Name:       p.Name,
			Arch:       p.Arch,
			Version:    p.Version,
			Status:     p.Status,
			Manual:     p.InstallReason == db.ReasonManual,
			Pinned:     p.Pinned,
			Repository: p.Repository,
		}
	}

	bestRemote := make(map[string]repo.LoadedPackage)
	for _, lp := range remote {
		key := lp.Name + "@" + lp.Arch
		cur, ok := bestRemote[key]
		if !ok || libsolver.CompareEVR(lp.Version, cur.Version) > 0 ||
			(libsolver.CompareEVR(lp.Version, cur.Version) == 0 && lp.Priority > cur.Priority) {
			bestRemote[key] = lp
		}
	}
	for key, lp := range bestRemote {
		if _, exists := entries[key]; exists {
			continue
		}
		entries[key] = listEntry{
			Name: lp.Name, Arch: lp.Arch, Version: lp.Version,
			Status: "not-installed", Repository: lp.Repo,
		}
	}

	out := make([]listEntry, 0, len(entries))
	for _, e := range entries {
		out = append(out, e)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		return out[i].Arch < out[j].Arch
	})
	return out, nil
}

func listStatusText(e listEntry) string {
	status := ""
	switch e.Status {
	case "installed", "":
		status = "已安装"
	case "config-files":
		status = "配置文件残留"
	default:
		status = "未安装"
	}
	if e.Status == "installed" || e.Status == "" || e.Status == "config-files" {
		if e.Manual {
			status += "，手动"
		} else {
			status += "，自动"
		}
	}
	if e.Pinned {
		status += "，已固定"
	}
	return status
}

func cmdList(rootDir string) int {
	cfg, database, err := openEnv(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	entries, err := buildPackageList(cfg, database)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	for _, e := range entries {
		fmt.Printf("%s:%s %s [%s]\n", e.Name, e.Arch, e.Version, listStatusText(e))
	}
	return 0
}

func cmdOwns(rootDir string, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm owns <absolute-path>")
		return 1
	}
	cfg, database, err := openEnv(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	owners, err := pkgfs.FindFileOwners(cfg, args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if len(owners) == 0 {
		fmt.Printf("%s is not owned by any package\n", args[0])
		return 1
	}
	for _, o := range owners {
		fmt.Printf("%s is owned by %s:%s\n", args[0], o.PkgName, o.PkgArch)
	}
	return 0
}

func cmdPin(rootDir string, args []string, pinned bool) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm hold|unhold <pkg[:arch]>")
		return 1
	}
	name, arch := args[0], ""
	if i := strings.IndexByte(name, ':'); i >= 0 {
		arch = name[i+1:]
		name = name[:i]
	}
	cfg, database, err := openEnv(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()
	release, err := acquireWriteLock(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer release()

	if err := database.SetPinned(name, arch, pinned); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	state := "unpinned"
	if pinned {
		state = "pinned"
	}
	fmt.Printf("%s: %s\n", args[0], state)
	return 0
}

func cmdUpdate(rootDir string) int {
	cfg, database, err := openEnv(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()
	release, err := acquireWriteLock(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer release()

	repos, err := cfg.LoadRepos()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	for _, rc := range repos {
		if !rc.Enabled {
			continue
		}
		fmt.Printf("Syncing %s (priority=%d)...\n", rc.Name, rc.Priority)
		if err := repo.SyncRepo(cfg, rc); err != nil {
			fmt.Fprintf(os.Stderr, "error syncing %s: %v\n", rc.Name, err)
			return 1
		}
	}
	fmt.Println("Repositories synchronized.")
	return 0
}

func cmdRecovery(rootDir string) int {
	cfg, database, err := openEnv(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	msg, err := tx.NewEngine(cfg, database).Recover()
	if err != nil {
		fmt.Fprintf(os.Stderr, "recovery failed: %v\n", err)
		return 1
	}
	fmt.Println(msg)
	return 0
}

func cmdTriggers(rootDir string, args []string) int {
	cfg, database, err := openEnv(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	pending, err := pkgfs.ListPendingTriggers(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	runNow := len(args) > 0 && args[0] == "--run"
	if !runNow {
		for _, name := range pending {
			fmt.Println(name)
		}
		return 0
	}
	release, err := acquireWriteLock(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer release()

	all, _ := triggers.LoadAll(cfg.TriggersDir())
	byName := make(map[string]triggers.Trigger, len(all))
	for _, t := range all {
		byName[t.Name] = t
	}
	for _, name := range pending {
		t, ok := byName[name]
		if !ok {
			_ = pkgfs.ClearPendingTrigger(cfg, name)
			continue
		}
		skipped, err := triggers.Run(t, cfg.RootDir, cfg.IsCustomRoot())
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		} else if !skipped {
			_ = pkgfs.ClearPendingTrigger(cfg, name)
		}
	}
	return 0
}

func cmdTriggerRun(rootDir string, args []string) int {
	fs := flag.NewFlagSet("trigger-run", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory (empty-root / chroot support)")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm trigger-run [--root <dir>] <trigger>...")
		return 1
	}

	cfg, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()
	release, err := acquireWriteLock(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer release()

	if err := tx.RunNamedTriggers(cfg, database, fs.Args()); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return 0
}

func cmdHistory(rootDir string) int {
	cfg, database, err := openEnv(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	hist, err := pkgfs.ListTransactions(cfg, 20)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	for _, h := range hist {
		fmt.Printf("#%-4d %s  mode=%-10s success=%v\n", h.ID, time.Unix(h.Timestamp, 0).Format(time.RFC3339), h.Mode, h.Success)
	}
	return 0
}
