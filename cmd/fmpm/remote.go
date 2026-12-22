package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/downloader"
	"github.com/flmpst/fmpm/internal/i18n"
	"github.com/flmpst/fmpm/internal/repo"
	"github.com/flmpst/fmpm/internal/solverbridge"
	"github.com/flmpst/fmpm/internal/tx"
	"github.com/flmpst/libsolver"
)

func cmdInstall(rootDir string, args []string) int {
	fs := flag.NewFlagSet("install", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	yes := fs.Bool("y", false, "Skip confirmation prompt")
	dryRun := fs.Bool("dry-run", false, "Print resolved plan without executing")
	overwrite := fs.Bool("overwrite", false, "Overwrite untracked files on disk")
	dbOnly := fs.Bool("db-only", false, "Record in DB without writing files")
	allowRemove := fs.Bool("allow-remove", false, "Allow removing protected packages to resolve conflicts")
	allowVendor := fs.Bool("allow-vendor-change", false, "Allow switching repository vendor")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm install [options] <pkg|.flp>...")
		return 1
	}

	// If all arguments are fur/<pkg> targets, build non-root via pkgbuilder and install atomically
	allFUR := true
	for _, a := range fs.Args() {
		if !strings.HasPrefix(a, "fur/") {
			allFUR = false
			break
		}
	}
	if allFUR {
		return installFURTargets(*rootFlag, fs.Args(), tx.InstallOptions{
			Overwrite: *overwrite,
			DBOnly:    *dbOnly,
			Manual:    true,
		})
	}

	// If all arguments are local .flp files, route directly to local transactional install
	allLocal := true
	for _, a := range fs.Args() {
		if !strings.HasSuffix(a, ".flp") {
			if _, err := os.Stat(a); err != nil {
				allLocal = false
				break
			}
		}
	}
	if allLocal {
		return executeLocalPaths(*rootFlag, fs.Args(), tx.InstallOptions{
			Overwrite: *overwrite,
			DBOnly:    *dbOnly,
			Manual:    true,
		})
	}

	cfg, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	var targets []libsolver.Target
	requestedNames := make(map[string]bool)
	for _, raw := range fs.Args() {
		targets = append(targets, libsolver.Target{Name: raw, Action: libsolver.ActionInstall})
		name := raw
		if i := strings.IndexByte(name, ':'); i >= 0 {
			name = name[:i]
		}
		requestedNames[name] = true
	}

	bridge := solverbridge.New(cfg, database)
	out, remoteIdx, err := bridge.Resolve(targets, *allowRemove, *allowVendor)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return executeSolverPlan(cfg, database, out, remoteIdx, requestedNames, *yes, *dryRun, *overwrite)
}

func cmdUpgrade(rootDir string, args []string) int {
	fs := flag.NewFlagSet("upgrade", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	yes := fs.Bool("y", false, "Skip confirmation prompt")
	dryRun := fs.Bool("dry-run", false, "Print resolved plan without executing")
	overwrite := fs.Bool("overwrite", false, "Overwrite untracked files on disk")
	allowRemove := fs.Bool("allow-remove", false, "Allow removing protected packages")
	allowVendor := fs.Bool("allow-vendor-change", false, "Allow switching repository vendor")
	_ = fs.Parse(args)

	cfg, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	bridge := solverbridge.New(cfg, database)
	out, remoteIdx, err := bridge.ResolveUpgradeAll(fs.Args(), *allowRemove, *allowVendor)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return executeSolverPlan(cfg, database, out, remoteIdx, nil, *yes, *dryRun, *overwrite)
}

func cmdRemove(rootDir string, args []string) int {
	fs := flag.NewFlagSet("remove", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	yes := fs.Bool("y", false, "Skip confirmation prompt")
	dryRun := fs.Bool("dry-run", false, "Print resolved plan without executing")
	_ = fs.Parse(args)

	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm remove [options] <pkg[:arch]>...")
		return 1
	}

	cfg, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	for _, raw := range fs.Args() {
		if p, err := findPackage(database, raw); err == nil && p.Status == "config-files" {
			fmt.Fprintf(os.Stderr, "error: %s:%s is in config-files state; use fmpm purge\n", p.Name, p.Arch)
			return 1
		}
	}

	var targets []libsolver.Target
	for _, raw := range fs.Args() {
		targets = append(targets, libsolver.Target{Name: raw, Action: libsolver.ActionRemove})
	}

	bridge := solverbridge.New(cfg, database)
	out, remoteIdx, err := bridge.Resolve(targets, true, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	return executeSolverPlan(cfg, database, out, remoteIdx, nil, *yes, *dryRun, false)
}

func cmdAutoremove(rootDir string, args []string) int {
	fs := flag.NewFlagSet("autoremove", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	yes := fs.Bool("y", false, "Skip confirmation prompt")
	dryRun := fs.Bool("dry-run", false, "Print orphan packages without removing")
	_ = fs.Parse(args)

	cfg, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	bridge := solverbridge.New(cfg, database)
	orphans, err := bridge.FindOrphans()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if len(orphans) == 0 {
		fmt.Println("No orphaned dependency packages to remove.")
		return 0
	}

	var rmTargets []tx.RemoveTarget
	fmt.Println(i18n.T("tx.summary_header"))
	for _, p := range orphans {
		fmt.Printf("  REMOVE   %s:%s (%s) [orphan]\n", p.Name, p.Arch, p.Version)
		rmTargets = append(rmTargets, tx.RemoveTarget{Name: p.Name, Arch: p.Arch})
	}
	if *dryRun {
		return 0
	}
	if !*yes && !confirmPrompt() {
		fmt.Println(i18n.T("tx.aborted"))
		return 0
	}

	bar, progressFn := newTxProgress("自动清理软件包")
	err = tx.NewEngine(cfg, database).RemovePackagesWithOptions(rmTargets, tx.RemoveOptions{Progress: progressFn})
	bar.Done()
	if err != nil {
		fmt.Fprintf(os.Stderr, "autoremove failed: %v\n", err)
		return 1
	}
	fmt.Println(i18n.T("tx.done"))
	return 0
}

func cmdSearch(rootDir string, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm search <query>")
		return 1
	}
	cfg, err := config.Load(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	loaded, err := repo.LoadAllPackages(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	q := strings.ToLower(args[0])
	type hit struct {
		repo, name, arch, version, description string
	}
	var hits []hit
	seen := make(map[string]bool)
	for _, lp := range loaded {
		if !strings.Contains(strings.ToLower(lp.Name), q) && !strings.Contains(strings.ToLower(lp.Meta.Description), q) {
			continue
		}
		key := lp.Repo + "\x00" + lp.Name + "\x00" + lp.Arch + "\x00" + lp.Version
		if seen[key] {
			continue
		}
		seen[key] = true
		hits = append(hits, hit{repo: lp.Repo, name: lp.Name, arch: lp.Arch, version: lp.Version, description: lp.Meta.Description})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].name != hits[j].name {
			return hits[i].name < hits[j].name
		}
		if c := libsolver.CompareEVR(hits[i].version, hits[j].version); c != 0 {
			return c > 0
		}
		return hits[i].repo < hits[j].repo
	})
	if len(hits) > 50 {
		hits = hits[:50]
	}
	if len(hits) == 0 {
		fmt.Println("No matching packages found.")
		return 0
	}
	for _, h := range hits {
		fmt.Printf("%s/%s:%s %s\n", h.repo, h.name, h.arch, h.version)
	}
	return 0
}

func cmdInfo(rootDir string, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm info <pkg[:arch]>")
		return 1
	}
	cfg, err := config.Load(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	name, arch := splitPkgArg(args[0])
	loaded, err := repo.LoadAllPackages(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	var best *repo.LoadedPackage
	for i := range loaded {
		lp := &loaded[i]
		if lp.Name != name || (arch != "" && lp.Arch != arch) {
			continue
		}
		if best == nil || libsolver.CompareEVR(lp.Version, best.Version) > 0 ||
			(libsolver.CompareEVR(lp.Version, best.Version) == 0 && lp.Priority > best.Priority) {
			best = lp
		}
	}
	if best == nil {
		fmt.Fprintf(os.Stderr, "package %q not found in synced repositories\n", args[0])
		return 1
	}
	fmt.Printf("Name:         %s\nArch:         %s\nVersion:      %s\nRepository:   %s\nInstall Size: %d bytes\n",
		best.Name, best.Arch, best.Version, best.Repo, best.Meta.InstallSize)
	return 0
}

func executeSolverPlan(
	cfg *config.Config,
	database *db.DB,
	out libsolver.OutputData,
	remoteIdx map[string]solverbridge.RemoteRecord,
	requestedNames map[string]bool,
	yes, dryRun, overwrite bool,
) int {
	if out.Status != "SUCCESS" {
		if out.ConflictReport != nil {
			fmt.Fprintf(os.Stderr, "%s\n", out.ConflictReport.Message)
			for _, s := range out.ConflictReport.Suggestions {
				fmt.Fprintf(os.Stderr, "  建议: %s\n", s)
			}
		} else {
			fmt.Fprintln(os.Stderr, "dependency resolution failed")
		}
		return 1
	}
	if len(out.TransactionPlan) == 0 {
		fmt.Println("Nothing to do — system is already up to date.")
		return 0
	}

	fmt.Println(i18n.T("tx.summary_header"))
	var installs []libsolver.TransactionRecord
	var removes []tx.RemoveTarget
	for _, rec := range out.TransactionPlan {
		switch rec.Action {
		case libsolver.ActionRemove:
			fmt.Printf("  %-9s %s:%s %s [%s]\n", rec.Action, rec.PackageName, rec.Architecture, rec.OldVersion, rec.Reason)
			removes = append(removes, tx.RemoveTarget{Name: rec.PackageName, Arch: rec.Architecture})
		case libsolver.ActionUpgrade, libsolver.ActionDowngrade:
			fmt.Printf("  %-9s %s:%s %s -> %s (%s)\n", rec.Action, rec.PackageName, rec.Architecture, rec.OldVersion, rec.NewVersion, rec.Repository)
			installs = append(installs, rec)
		default:
			fmt.Printf("  %-9s %s:%s %s (%s)\n", rec.Action, rec.PackageName, rec.Architecture, rec.NewVersion, rec.Repository)
			installs = append(installs, rec)
		}
	}
	if dryRun {
		return 0
	}
	if !yes && !confirmPrompt() {
		fmt.Println(i18n.T("tx.aborted"))
		return 0
	}

	eng := tx.NewEngine(cfg, database)

	// Downloads stay interruptible. Once files start being installed or
	// removed, keep the process alive until every transaction has finished.
	var unblock func()
	protect := func() {
		if unblock == nil {
			unblock = tx.BlockInterrupts()
		}
	}
	defer func() {
		if unblock != nil {
			unblock()
		}
	}()

	release, err := acquireWriteLock(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer release()

	// Download & install/upgrade packages first (or remove if pure removal)
	if len(installs) > 0 {
		repoMap := make(map[string]config.RepoConfig)
		if repos, err := cfg.LoadRepos(); err == nil {
			for _, rc := range repos {
				repoMap[rc.Name] = rc
			}
		}

		var dlItems []downloader.Item
		for _, rec := range installs {
			key := fmt.Sprintf("%s@%s:%s#%s", rec.PackageName, rec.Architecture, rec.NewVersion, rec.Repository)
			rr, ok := remoteIdx[key]
			if !ok {
				rr, ok = remoteIdx[fmt.Sprintf("%s@%s:%s", rec.PackageName, rec.Architecture, rec.NewVersion)]
			}
			if !ok {
				fmt.Fprintf(os.Stderr, "error: missing remote record for %s:%s %s\n", rec.PackageName, rec.Architecture, rec.NewVersion)
				return 1
			}
			rc, ok := repoMap[rr.Repo]
			if !ok || len(rc.Mirrors) == 0 {
				fmt.Fprintf(os.Stderr, "error: no mirrors configured for repository %s\n", rr.Repo)
				return 1
			}
			var urls []string
			for _, m := range rc.Mirrors {
				urls = append(urls, repo.PackageURL(rc, m, rr.Arch, rr.Filename))
			}
			dlItems = append(dlItems, downloader.Item{
				Name:     rr.Name,
				Filename: filepath.Base(rr.Filename),
				URLs:     urls,
				SHA256:   rr.SHA256,
				Size:     rr.FileSize,
			})
		}

		dl := downloader.New(filepath.Join(cfg.CacheDir, "packages"), cfg.Download.Concurrency, cfg.Download.TimeoutSec)
		dlBar, dlProgress := newDownloadProgress("下载软件包", dlItems)
		dl.Progress = dlProgress
		localPaths, err := dl.DownloadAll(dlItems)
		dlBar.Done()
		if err != nil {
			fmt.Fprintf(os.Stderr, "download failed: %v\n", err)
			return 1
		}
		protect()

		// Install each package preserving manual vs dependency install_reason
		for i, p := range localPaths {
			rec := installs[i]
			isManual := requestedNames[rec.PackageName]
			bar, progressFn := newTxProgress("安装 " + rec.PackageName)
			notices, err := eng.InstallLocalArchives([]string{p}, tx.InstallOptions{
				Overwrite:  overwrite,
				Manual:     isManual,
				Repository: rec.Repository,
				Progress:   progressFn,
				SkipLock:   true,
			})
			bar.Done()
			if err != nil {
				fmt.Fprintf(os.Stderr, "install failed (%s): %v\n", rec.PackageName, err)
				return 1
			}
			for _, n := range notices {
				fmt.Println(n)
			}
		}
	}

	if len(removes) > 0 {
		protect()
		bar, progressFn := newTxProgress("删除软件包")
		err := eng.RemovePackagesWithOptions(removes, tx.RemoveOptions{Progress: progressFn, SkipLock: true})
		bar.Done()
		if err != nil {
			fmt.Fprintf(os.Stderr, "remove failed: %v\n", err)
			return 1
		}
	}

	fmt.Println(i18n.T("tx.done"))
	return 0
}

func executeLocalPaths(rootDir string, paths []string, opts tx.InstallOptions) int {
	cfg, database, err := openEnv(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	eng := tx.NewEngine(cfg, database)
	bar, progressFn := newTxProgress("安装软件包")
	opts.Progress = progressFn
	notices, err := eng.InstallLocalArchives(paths, opts)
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

func confirmPrompt() bool {
	fmt.Print(i18n.T("tx.confirm"))
	rd := bufio.NewReader(os.Stdin)
	line, _ := rd.ReadString('\n')
	ans := strings.TrimSpace(strings.ToLower(line))
	return ans == "" || ans == "y" || ans == "yes"
}
