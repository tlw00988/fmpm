package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/downloader"
	"github.com/flmpst/fmpm/internal/flp"
	"github.com/flmpst/fmpm/internal/pkgfs"
	"github.com/flmpst/fmpm/internal/repo"
	"github.com/flmpst/fmpm/internal/solverbridge"
	"github.com/flmpst/fmpm/internal/tx"
	"github.com/flmpst/libsolver"
)

func splitPkgArg(raw string) (name, arch string) {
	if i := strings.IndexByte(raw, ':'); i >= 0 {
		return raw[:i], raw[i+1:]
	}
	return raw, ""
}

func findPackage(database *db.DB, raw string) (*db.InstalledPackage, error) {
	name, arch := splitPkgArg(raw)
	if arch != "" {
		p, err := database.GetPackage(name, arch)
		if err != nil {
			return nil, err
		}
		if p == nil {
			return nil, fmt.Errorf("package %s:%s is not installed", name, arch)
		}
		return p, nil
	}
	pkgs, err := database.ListPackages()
	if err != nil {
		return nil, err
	}
	var matches []db.InstalledPackage
	for _, p := range pkgs {
		if p.Name == name {
			matches = append(matches, p)
		}
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("package %s is not installed", name)
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("package %s is installed for multiple architectures; specify name:arch", name)
	}
	return &matches[0], nil
}

func lookupRemote(index map[string]solverbridge.RemoteRecord, name, arch, version, repository string) (solverbridge.RemoteRecord, bool) {
	if repository != "" {
		key := fmt.Sprintf("%s@%s:%s#%s", name, arch, version, repository)
		if rr, ok := index[key]; ok {
			return rr, true
		}
	}
	rr, ok := index[fmt.Sprintf("%s@%s:%s", name, arch, version)]
	return rr, ok
}

func latestRemote(index map[string]solverbridge.RemoteRecord, name, arch string) (solverbridge.RemoteRecord, bool) {
	var best solverbridge.RemoteRecord
	found := false
	seen := make(map[string]bool)
	for _, rr := range index {
		if rr.Name != name || (arch != "" && rr.Arch != arch) {
			continue
		}
		k := rr.Repo + "\x00" + rr.Name + "\x00" + rr.Arch + "\x00" + rr.Version
		if seen[k] {
			continue
		}
		seen[k] = true
		if !found || libsolver.CompareEVR(rr.Version, best.Version) > 0 ||
			(libsolver.CompareEVR(rr.Version, best.Version) == 0 && rr.Priority > best.Priority) {
			best = rr
			found = true
		}
	}
	return best, found
}

func downloadRecords(cfg *config.Config, records []solverbridge.RemoteRecord) ([]string, error) {
	repos, err := cfg.LoadRepos()
	if err != nil {
		return nil, err
	}
	repoMap := make(map[string]config.RepoConfig, len(repos))
	for _, rc := range repos {
		repoMap[rc.Name] = rc
	}
	items := make([]downloader.Item, 0, len(records))
	for _, rr := range records {
		rc, ok := repoMap[rr.Repo]
		if !ok || len(rc.Mirrors) == 0 {
			return nil, fmt.Errorf("no mirrors configured for repository %s", rr.Repo)
		}
		var urls []string
		for _, m := range rc.Mirrors {
			urls = append(urls, repo.PackageURL(rc, m, rr.Arch, rr.Filename))
		}
		items = append(items, downloader.Item{
			Name:     rr.Name,
			Filename: filepath.Base(rr.Filename),
			URLs:     urls,
			SHA256:   rr.SHA256,
			Size:     rr.FileSize,
		})
	}
	dl := downloader.New(filepath.Join(cfg.CacheDir, "packages"), cfg.Download.Concurrency, cfg.Download.TimeoutSec)
	bar, progressFn := newDownloadProgress("下载软件包", items)
	dl.Progress = progressFn
	paths, err := dl.DownloadAll(items)
	bar.Done()
	return paths, err
}

func cmdDownload(rootDir string, args []string) int {
	fs := flag.NewFlagSet("download", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm download [options] <pkg>...")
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

	var targets []libsolver.Target
	for _, raw := range fs.Args() {
		targets = append(targets, libsolver.Target{Name: raw, Action: libsolver.ActionInstall})
	}
	bridge := solverbridge.New(cfg, database)
	out, remoteIdx, err := bridge.Resolve(targets, false, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	if out.Status != "SUCCESS" {
		if out.ConflictReport != nil {
			fmt.Fprintln(os.Stderr, out.ConflictReport.Message)
		} else {
			fmt.Fprintln(os.Stderr, "dependency resolution failed")
		}
		return 1
	}

	var records []solverbridge.RemoteRecord
	seen := make(map[string]bool)
	covered := make(map[string]bool)
	coveredName := make(map[string]bool)
	add := func(rr solverbridge.RemoteRecord) {
		k := fmt.Sprintf("%s@%s:%s#%s", rr.Name, rr.Arch, rr.Version, rr.Repo)
		if seen[k] {
			return
		}
		seen[k] = true
		records = append(records, rr)
	}
	for _, rec := range out.TransactionPlan {
		if rec.Action == libsolver.ActionRemove {
			continue
		}
		rr, ok := lookupRemote(remoteIdx, rec.PackageName, rec.Architecture, rec.NewVersion, rec.Repository)
		if !ok {
			fmt.Fprintf(os.Stderr, "error: missing remote record for %s:%s %s\n", rec.PackageName, rec.Architecture, rec.NewVersion)
			return 1
		}
		add(rr)
		covered[rec.PackageName+"@"+rec.Architecture] = true
		coveredName[rec.PackageName] = true
	}
	for _, raw := range fs.Args() {
		name, arch := splitPkgArg(raw)
		if arch != "" {
			if covered[name+"@"+arch] {
				continue
			}
		} else if coveredName[name] {
			continue
		}
		rr, ok := latestRemote(remoteIdx, name, arch)
		if !ok {
			fmt.Fprintf(os.Stderr, "error: no repository record for %s\n", raw)
			return 1
		}
		add(rr)
	}

	if len(records) == 0 {
		fmt.Println("Nothing to download.")
		return 0
	}
	paths, err := downloadRecords(cfg, records)
	if err != nil {
		fmt.Fprintf(os.Stderr, "download failed: %v\n", err)
		return 1
	}
	for _, p := range paths {
		fmt.Println(p)
	}
	return 0
}

func cmdReinstall(rootDir string, args []string) int {
	fs := flag.NewFlagSet("reinstall", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	yes := fs.Bool("y", false, "Skip confirmation prompt")
	dryRun := fs.Bool("dry-run", false, "Print packages without reinstalling")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm reinstall [options] <pkg>...")
		return 1
	}
	cfg, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	bridge := solverbridge.New(cfg, database)
	remoteIdx, err := bridge.RemoteIndex()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	type reinstallItem struct {
		rec    solverbridge.RemoteRecord
		manual bool
	}
	var items []reinstallItem
	seen := make(map[string]bool)
	for _, raw := range fs.Args() {
		pkg, err := findPackage(database, raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		if pkg.Status != "installed" {
			fmt.Fprintf(os.Stderr, "error: package %s:%s is in %s state; use purge or install\n", pkg.Name, pkg.Arch, pkg.Status)
			return 1
		}
		rr, ok := lookupRemote(remoteIdx, pkg.Name, pkg.Arch, pkg.Version, "")
		if !ok {
			fmt.Fprintf(os.Stderr, "error: version %s of %s:%s is not available in synced repositories\n", pkg.Version, pkg.Name, pkg.Arch)
			return 1
		}
		key := fmt.Sprintf("%s@%s:%s#%s", rr.Name, rr.Arch, rr.Version, rr.Repo)
		if seen[key] {
			continue
		}
		seen[key] = true
		items = append(items, reinstallItem{rec: rr, manual: pkg.InstallReason == db.ReasonManual})
	}
	if len(items) == 0 {
		return 0
	}
	for _, item := range items {
		fmt.Printf("  REINSTALL %s:%s %s (%s)\n", item.rec.Name, item.rec.Arch, item.rec.Version, item.rec.Repo)
	}
	if *dryRun {
		return 0
	}
	if !*yes && !confirmPrompt() {
		fmt.Println("Aborted.")
		return 0
	}
	release, err := acquireWriteLock(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer release()
	records := make([]solverbridge.RemoteRecord, 0, len(items))
	for _, item := range items {
		records = append(records, item.rec)
	}
	paths, err := downloadRecords(cfg, records)
	if err != nil {
		fmt.Fprintf(os.Stderr, "download failed: %v\n", err)
		return 1
	}
	unblock := tx.BlockInterrupts()
	defer unblock()
	eng := tx.NewEngine(cfg, database)
	for i, path := range paths {
		bar, progressFn := newTxProgress("重装 " + items[i].rec.Name)
		notices, err := eng.InstallLocalArchives([]string{path}, tx.InstallOptions{
			Manual:     items[i].manual,
			Repository: items[i].rec.Repo,
			Progress:   progressFn,
			SkipLock:   true,
		})
		bar.Done()
		if err != nil {
			fmt.Fprintf(os.Stderr, "reinstall failed (%s): %v\n", items[i].rec.Name, err)
			return 1
		}
		for _, n := range notices {
			fmt.Println(n)
		}
	}
	fmt.Println("Reinstall complete.")
	return 0
}

func cmdClean(rootDir string, args []string) int {
	fs := flag.NewFlagSet("clean", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	_ = fs.Parse(args)
	cfg, err := config.Load(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	release, err := acquireWriteLock(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer release()
	removed := 0
	for _, dir := range []string{filepath.Join(cfg.CacheDir, "packages"), filepath.Join(cfg.CacheDir, "install_tmp")} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		for _, e := range entries {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				return 1
			}
			removed++
		}
	}
	fmt.Printf("Cleaned %d cached item(s).\n", removed)
	return 0
}

func verifyPackageFiles(cfg *config.Config, database *db.DB, pkg db.InstalledPackage) ([]string, error) {
	files, err := pkgfs.ReadPackageFiles(cfg, pkg.Name, pkg.Arch)
	if err != nil {
		return nil, err
	}
	var issues []string
	for _, f := range files {
		full := filepath.Join(cfg.RootDir, strings.TrimPrefix(f.Path, "/"))
		st, err := os.Lstat(full)
		if err != nil {
			issues = append(issues, fmt.Sprintf("%s: missing", f.Path))
			continue
		}
		switch f.Type {
		case "reg":
			if f.SHA256 != "" {
				sum, err := flp.HashFile(full)
				if err != nil {
					issues = append(issues, fmt.Sprintf("%s: %v", f.Path, err))
					continue
				}
				if sum != f.SHA256 {
					issues = append(issues, fmt.Sprintf("%s: sha256 mismatch", f.Path))
				}
			}
		case "sym":
			if st.Mode()&os.ModeSymlink == 0 {
				issues = append(issues, fmt.Sprintf("%s: expected symlink", f.Path))
			}
		}
	}
	return issues, nil
}

func cmdVerify(rootDir string, args []string) int {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	_ = fs.Parse(args)
	cfg, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	var pkgs []db.InstalledPackage
	if fs.NArg() == 0 {
		pkgs, err = database.ListPackages()
	} else {
		for _, raw := range fs.Args() {
			p, err := findPackage(database, raw)
			if err != nil {
				fmt.Fprintf(os.Stderr, "error: %v\n", err)
				return 1
			}
			pkgs = append(pkgs, *p)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	totalIssues := 0
	for _, p := range pkgs {
		issues, err := verifyPackageFiles(cfg, database, p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error verifying %s:%s: %v\n", p.Name, p.Arch, err)
			return 1
		}
		for _, issue := range issues {
			fmt.Println(issue)
			totalIssues++
		}
	}
	if totalIssues > 0 {
		fmt.Printf("Verification failed: %d issue(s).\n", totalIssues)
		return 1
	}
	fmt.Println("Verification OK.")
	return 0
}

func splitConstraint(s string) (name, constraint string) {
	for _, op := range []string{">=", "<=", "!=", "=", ">", "<"} {
		if idx := strings.Index(s, op); idx > 0 {
			return strings.TrimSpace(s[:idx]), strings.TrimSpace(s[idx:])
		}
	}
	return strings.TrimSpace(s), ""
}

func satisfiesInstalled(installed []db.InstalledPackage, depName, constraint string) bool {
	depName, depArch := splitPkgArg(depName)
	for _, p := range installed {
		if p.Name != depName || (depArch != "" && p.Arch != depArch) {
			continue
		}
		if libsolver.SatisfiesDependency(libsolver.Package{Name: p.Name, Version: p.Version, Architecture: p.Arch}, depName, constraint) {
			return true
		}
	}
	return false
}

func cmdCheck(rootDir string, args []string) int {
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	_ = fs.Parse(args)
	_, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	installed, err := database.ListInstalledPackages()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	issues := 0
	for _, p := range installed {
		var meta flp.Meta
		if err := json.Unmarshal([]byte(p.MetaJSON), &meta); err != nil {
			fmt.Printf("%s:%s: invalid metadata: %v\n", p.Name, p.Arch, err)
			issues++
			continue
		}
		for _, rawDep := range meta.Depends {
			ok := false
			for _, alt := range strings.Split(rawDep, "|") {
				name, constraint := splitConstraint(strings.TrimSpace(alt))
				if name != "" && satisfiesInstalled(installed, name, constraint) {
					ok = true
					break
				}
			}
			if !ok {
				fmt.Printf("%s:%s: unsatisfied dependency %s\n", p.Name, p.Arch, rawDep)
				issues++
			}
		}
		for _, rawConf := range meta.Conflicts {
			name, constraint := splitConstraint(strings.TrimSpace(rawConf))
			if name == "" {
				continue
			}
			for _, other := range installed {
				if other.Name == p.Name && other.Arch == p.Arch {
					continue
				}
				if satisfiesInstalled([]db.InstalledPackage{other}, name, constraint) {
					fmt.Printf("%s:%s: conflicts with installed %s:%s (%s)\n", p.Name, p.Arch, other.Name, other.Arch, rawConf)
					issues++
				}
			}
		}
	}
	if issues > 0 {
		fmt.Printf("Check failed: %d issue(s).\n", issues)
		return 1
	}
	fmt.Println("Check OK.")
	return 0
}

func cmdShow(rootDir string, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm show <pkg[:arch]>")
		return 1
	}
	cfg, database, err := openEnv(rootDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	name, arch := splitPkgArg(args[0])
	bridge := solverbridge.New(cfg, database)
	remoteIdx, err := bridge.RemoteIndex()
	if err == nil {
		if rr, ok := latestRemote(remoteIdx, name, arch); ok {
			m := rr.Meta
			fmt.Printf("Package:      %s\nArch:         %s\nVersion:      %s\nRepository:   %s\n",
				rr.Name, rr.Arch, rr.Version, rr.Repo)
			if m.Description != "" {
				fmt.Printf("Description:  %s\n", m.Description)
			}
			if m.License != "" {
				fmt.Printf("License:      %s\n", m.License)
			}
			if m.Builder != "" {
				fmt.Printf("Builder:      %s\n", m.Builder)
			}
			if m.Homepage != "" {
				fmt.Printf("Homepage:     %s\n", m.Homepage)
			}
			if len(m.Depends) > 0 {
				fmt.Printf("Depends:      %s\n", strings.Join(m.Depends, ", "))
			}
			if len(m.Conflicts) > 0 {
				fmt.Printf("Conflicts:    %s\n", strings.Join(m.Conflicts, ", "))
			}
			installSize := m.InstallSize
			if pkg, _ := database.GetPackage(rr.Name, rr.Arch); pkg != nil {
				if pkg.InstallSize > 0 {
					installSize = pkg.InstallSize
				}
			}
			fmt.Printf("Install-Size: %d\nFilename:     %s\nSHA256:       %s\n", installSize, rr.Filename, rr.SHA256)
			if pkg, _ := database.GetPackage(rr.Name, rr.Arch); pkg != nil {
				fmt.Printf("Status:       %s\n", pkg.Status)
			}
			return 0
		}
	}

	pkg, err := findPackage(database, args[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: package %s not found\n", args[0])
		return 1
	}
	var meta flp.Meta
	_ = json.Unmarshal([]byte(pkg.MetaJSON), &meta)
	fmt.Printf("Package:      %s\nArch:         %s\nVersion:      %s\nStatus:       %s\n",
		pkg.Name, pkg.Arch, pkg.Version, pkg.Status)
	if meta.Description != "" {
		fmt.Printf("Description:  %s\n", meta.Description)
	}
	if meta.License != "" {
		fmt.Printf("License:      %s\n", meta.License)
	}
	if meta.Homepage != "" {
		fmt.Printf("Homepage:     %s\n", meta.Homepage)
	}
	if len(meta.Depends) > 0 {
		fmt.Printf("Depends:      %s\n", strings.Join(meta.Depends, ", "))
	}
	if len(meta.Conflicts) > 0 {
		fmt.Printf("Conflicts:    %s\n", strings.Join(meta.Conflicts, ", "))
	}
	if protected, err := pkgfs.ReadConffiles(cfg, pkg.Name, pkg.Arch); err == nil && len(protected) > 0 {
		fmt.Printf("Protected:    %s\n", strings.Join(protected, ", "))
	}
	fmt.Printf("Install-Size: %d\n", pkg.InstallSize)
	return 0
}

func cmdPurge(rootDir string, args []string) int {
	fs := flag.NewFlagSet("purge", flag.ExitOnError)
	rootFlag := fs.String("root", rootDir, "Target root directory")
	yes := fs.Bool("y", false, "Skip confirmation prompt")
	dryRun := fs.Bool("dry-run", false, "Print packages without purging")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		fmt.Fprintln(os.Stderr, "usage: fmpm purge [options] <pkg>...")
		return 1
	}
	cfg, database, err := openEnv(*rootFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer database.Close()

	var targets []tx.RemoveTarget
	seen := make(map[string]bool)
	for _, raw := range fs.Args() {
		pkg, err := findPackage(database, raw)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		key := pkg.Name + "@" + pkg.Arch
		if seen[key] {
			continue
		}
		seen[key] = true
		fmt.Printf("  PURGE     %s:%s %s [%s]\n", pkg.Name, pkg.Arch, pkg.Version, pkg.Status)
		targets = append(targets, tx.RemoveTarget{Name: pkg.Name, Arch: pkg.Arch})
	}
	if *dryRun {
		return 0
	}
	if !*yes && !confirmPrompt() {
		fmt.Println("Aborted.")
		return 0
	}
	unblock := tx.BlockInterrupts()
	defer unblock()
	release, err := acquireWriteLock(cfg)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return 1
	}
	defer release()
	eng := tx.NewEngine(cfg, database)
	var installed []tx.RemoveTarget
	for _, t := range targets {
		pkg, err := database.GetPackage(t.Name, t.Arch)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		if pkg != nil && pkg.Status == "installed" {
			installed = append(installed, t)
		}
	}

	// For installed packages, execute normal remove first. This creates the
	// config-files residual state when needed, then a second transaction purges
	// the residual files and record.
	if len(installed) > 0 {
		bar, progressFn := newTxProgress("卸载软件包")
		err := eng.RemovePackagesWithOptions(installed, tx.RemoveOptions{Progress: progressFn, SkipLock: true})
		bar.Done()
		if err != nil {
			fmt.Fprintf(os.Stderr, "remove failed: %v\n", err)
			return 1
		}
	}
	var residual []tx.RemoveTarget
	for _, t := range targets {
		pkg, err := database.GetPackage(t.Name, t.Arch)
		if err != nil {
			fmt.Fprintf(os.Stderr, "error: %v\n", err)
			return 1
		}
		if pkg != nil && pkg.Status == "config-files" {
			residual = append(residual, t)
		}
	}
	if len(residual) > 0 {
		bar, progressFn := newTxProgress("清除配置残留")
		err := eng.RemovePackagesWithOptions(residual, tx.RemoveOptions{Purge: true, Progress: progressFn, SkipLock: true})
		bar.Done()
		if err != nil {
			fmt.Fprintf(os.Stderr, "purge failed: %v\n", err)
			return 1
		}
	}
	fmt.Println("Purge complete.")
	return 0
}
