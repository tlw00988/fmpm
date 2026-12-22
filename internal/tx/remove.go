package tx

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/pkgfs"
	"github.com/flmpst/fmpm/internal/triggers"
	"github.com/flmpst/libsolver"
)

type RemoveTarget struct {
	Name string
	Arch string
}

// RemoveOptions controls removal behaviour.
type RemoveOptions struct {
	// Purge deletes prevent_file/config files and the residual package record.
	Purge    bool
	Progress func(step, total int, label string)
	// SkipLock is set by callers that already hold the package write lock for
	// the whole command. Nested transaction-level locking would deadlock.
	SkipLock bool
}

type removeItem struct {
	pkg       *db.InstalledPackage
	hooks     map[string]string
	files     []db.FileRecord
	rmFiles   []db.FileRecord
	keepFiles []db.FileRecord
	dirs      []string
	residual  bool
	purge     bool
	wasConfig bool
}

// RemovePackages removes packages without purging residual config files.
func (e *Engine) RemovePackages(targets []RemoveTarget) error {
	return e.RemovePackagesWithOptions(targets, RemoveOptions{})
}

// RemovePackagesWithOptions executes an atomic transactional removal of the
// specified packages. Normal remove keeps prevent_file files and records the
// package as config-files; Purge removes those files and the package record.
func (e *Engine) RemovePackagesWithOptions(targets []RemoveTarget, opts RemoveOptions) error {
	unblock := blockInterrupts()
	defer unblock()
	if len(targets) == 0 {
		return nil
	}
	if !opts.SkipLock {
		lock, err := AcquireLock(e.Cfg.LockPath())
		if err != nil {
			return err
		}
		defer lock.Release()
	}

	removingSet := make(map[string]bool)
	for _, t := range targets {
		removingSet[t.Name+"@"+t.Arch] = true
	}

	var list []removeItem
	for _, t := range targets {
		pkg, err := e.DB.GetPackage(t.Name, t.Arch)
		if err != nil {
			return err
		}
		if pkg == nil {
			return fmt.Errorf("package %s:%s is not installed", t.Name, t.Arch)
		}
		if pkg.Status == "config-files" && !opts.Purge {
			return fmt.Errorf("package %s:%s is in config-files state; use fmpm purge", t.Name, t.Arch)
		}
		hooks, err := pkgfs.ReadHooks(e.Cfg, t.Name, t.Arch)
		if err != nil {
			return err
		}
		protectedList, err := pkgfs.ReadConffiles(e.Cfg, t.Name, t.Arch)
		if err != nil {
			return err
		}
		protected := make(map[string]bool, len(protectedList))
		for _, p := range protectedList {
			protected[p] = true
		}
		files, err := pkgfs.ReadPackageFiles(e.Cfg, t.Name, t.Arch)
		if err != nil {
			return err
		}
		var dirs []string
		for _, f := range files {
			if f.Type == "dir" {
				dirs = append(dirs, f.Path)
			}
		}

		item := removeItem{
			pkg:       pkg,
			hooks:     hooks,
			files:     files,
			dirs:      dirs,
			purge:     opts.Purge,
			wasConfig: pkg.Status == "config-files",
		}
		item.residual = !opts.Purge &&
			(len(protected) > 0 || hooks["pre_purge"] != "" || hooks["post_purge"] != "")
		for _, f := range files {
			if f.Type == "dir" {
				continue
			}
			owners, _ := pkgfs.FindFileOwners(e.Cfg, f.Path)
			stillOwned := false
			for _, o := range owners {
				if !removingSet[o.PkgName+"@"+o.PkgArch] {
					stillOwned = true
					break
				}
			}
			if stillOwned {
				continue
			}
			if item.residual && protected[f.Path] {
				item.keepFiles = append(item.keepFiles, f)
				continue
			}
			item.rmFiles = append(item.rmFiles, f)
		}
		list = append(list, item)
	}
	reportProgress(opts.Progress, 1, 5, "准备卸载")

	// Lifecycle pre-remove/pre-purge hooks. These are non-fatal, matching v1.
	for _, item := range list {
		pkgKey := item.pkg.Name + ":" + item.pkg.Arch
		if item.purge {
			if err := runHookScript(e.Cfg, pkgKey, "pre_purge", item.hooks["pre_purge"]); err != nil {
				fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			}
		}
		if !(item.wasConfig && item.purge) {
			if err := runHookScript(e.Cfg, pkgKey, "pre_remove", item.hooks["pre_remove"]); err != nil {
				fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			}
		}
	}
	reportProgress(opts.Progress, 2, 5, "执行钩子")

	// Build the file journal.
	txID := fmt.Sprintf("tx-rm-%x", time.Now().UnixNano())
	journal := &Journal{TxID: txID, StartedAt: time.Now().Unix()}
	var touchedPaths []string
	var audits []FileAudit
	for _, item := range list {
		for _, f := range item.rmFiles {
			journal.Entries = append(journal.Entries, JournalEntry{
				FinalPath:  filepath.Join(e.Cfg.RootDir, strings.TrimPrefix(f.Path, "/")),
				RemoveOnly: true,
			})
			touchedPaths = append(touchedPaths, f.Path)
			audits = append(audits, FileAudit{
				PkgName: item.pkg.Name, PkgArch: item.pkg.Arch,
				Path: f.Path, Action: "removed", State: "removed", SHA256: f.SHA256,
			})
		}
		for _, f := range item.keepFiles {
			audits = append(audits, FileAudit{
				PkgName: item.pkg.Name, PkgArch: item.pkg.Arch,
				Path: f.Path, Action: "kept", State: "config-files", SHA256: f.SHA256,
			})
		}
	}
	if err := e.writeJournal(journal); err != nil {
		return err
	}
	if !e.Cfg.IsCustomRoot() {
		e.disableRemovedUnits(touchedPaths)
	}

	// Phase 3: move removed files aside.
	for i := range journal.Entries {
		ent := &journal.Entries[i]
		if _, err := os.Lstat(ent.FinalPath); err == nil {
			bak := ent.FinalPath + ".fmpm-old." + txID
			if err := os.Rename(ent.FinalPath, bak); err != nil {
				e.rollbackJournal(journal)
				return fmt.Errorf("remove %s: %w", ent.FinalPath, err)
			}
			ent.BackupPath = bak
		}
	}
	reportProgress(opts.Progress, 3, 5, "处理文件")

	allTriggers, _ := triggers.LoadAll(e.Cfg.TriggersDir())
	matchedTriggers := triggers.Match(allTriggers, touchedPaths, "remove")
	mode := "online"
	if e.Cfg.IsCustomRoot() {
		mode = "root"
	}
	var historyItems []pkgfs.TransactionItem
	for _, item := range list {
		action := libsolver.ActionRemove
		if item.purge {
			action = "PURGE"
		}
		historyItems = append(historyItems, pkgfs.TransactionItem{
			PkgName: item.pkg.Name, PkgArch: item.pkg.Arch,
			OldVersion: item.pkg.Version, Action: action,
		})
	}

	err := e.DB.Tx(func(tx *sql.Tx) error {
		for _, item := range list {
			if item.residual {
				if _, err := tx.Exec(`UPDATE packages SET status = 'config-files' WHERE name = ? AND arch = ?`, item.pkg.Name, item.pkg.Arch); err != nil {
					return err
				}
			} else {
				if _, err := tx.Exec(`DELETE FROM packages WHERE name = ? AND arch = ?`, item.pkg.Name, item.pkg.Arch); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		e.rollbackJournal(journal)
		return fmt.Errorf("db commit remove: %w", err)
	}
	reportProgress(opts.Progress, 4, 5, "提交事务")

	journal.DBCommitted = true
	_ = e.writeJournal(journal)

	// Phase 5: physically delete released files, then empty directories and info files.
	for _, ent := range journal.Entries {
		if ent.BackupPath != "" {
			_ = os.Remove(ent.BackupPath)
		}
	}
	for _, item := range list {
		dirs := append([]string(nil), item.dirs...)
		sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
		if !item.residual {
			_ = pkgfs.RemovePackageInfo(e.Cfg, item.pkg.Name, item.pkg.Arch)
		}
		var keepDirs []string
		for _, d := range dirs {
			full := filepath.Join(e.Cfg.RootDir, strings.TrimPrefix(d, "/"))
			ref, refErr := pkgfs.DirRefCount(e.Cfg, d)
			if item.residual {
				if refErr != nil || ref > 1 {
					keepDirs = append(keepDirs, d)
					continue
				}
			} else {
				if refErr == nil && ref != 0 {
					keepDirs = append(keepDirs, d)
					continue
				}
			}
			if entries, err := os.ReadDir(full); err == nil && len(entries) == 0 {
				_ = os.Remove(full)
				continue
			}
			keepDirs = append(keepDirs, d)
		}
		if item.residual {
			if err := pkgfs.WriteResidualInfo(e.Cfg, item.pkg.Name, item.pkg.Arch, item.keepFiles, keepDirs); err != nil {
				return fmt.Errorf("write residual info: %w", err)
			}
		}
	}
	if _, err := pkgfs.AppendTransaction(e.Cfg, mode, historyItems, audits); err != nil {
		return fmt.Errorf("write transaction history: %w", err)
	}
	e.runPathTriggers(touchedPaths)
	for _, t := range matchedTriggers {
		_ = pkgfs.AddPendingTrigger(e.Cfg, t.Name)
		skipped, tErr := triggers.Run(t, e.Cfg.RootDir, e.Cfg.IsCustomRoot())
		if tErr != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", tErr)
		} else if !skipped {
			_ = pkgfs.ClearPendingTrigger(e.Cfg, t.Name)
		}
	}

	// Post-remove hooks (non-fatal).
	for _, item := range list {
		pkgKey := item.pkg.Name + ":" + item.pkg.Arch
		if !(item.wasConfig && item.purge) {
			if err := runHookScript(e.Cfg, pkgKey, "post_remove", item.hooks["post_remove"]); err != nil {
				fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			}
		}
		if item.purge {
			if err := runHookScript(e.Cfg, pkgKey, "post_purge", item.hooks["post_purge"]); err != nil {
				fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			}
		}
	}

	_ = os.Remove(e.Cfg.JournalPath())
	reportProgress(opts.Progress, 5, 5, "完成")
	return nil
}
