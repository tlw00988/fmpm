package pkgfs

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/flp"
)

func baseName(name, arch string) string {
	return name + ":" + arch
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func relPath(p string) string {
	return strings.TrimPrefix(filepath.ToSlash(filepath.Clean(p)), "/")
}

func absPath(p string) string {
	p = filepath.ToSlash(p)
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

func splitSortedLines(lines []string) []string {
	seen := make(map[string]bool, len(lines))
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, ".") && strings.Contains(line, "..") {
			continue
		}
		if !seen[line] {
			seen[line] = true
			out = append(out, line)
		}
	}
	sort.Strings(out)
	return out
}

// WritePackageInfo writes <name>:<arch>.{list,conffiles,sha256s} and the
// lifecycle hook files under var/lib/fmpm/info.
func WritePackageInfo(cfg *config.Config, name, arch string, files []flp.ManifestEntry, conffiles []string, hooks map[string]string) error {
	base := baseName(name, arch)
	dir := cfg.InfoDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}

	var listLines []string
	var shaLines []string
	for _, f := range files {
		rel := relPath(f.Path)
		if rel == "" || rel == "." {
			continue
		}
		listLines = append(listLines, rel)
		if f.Type == "reg" && f.SHA256 != "" {
			shaLines = append(shaLines, fmt.Sprintf("%s  %s", f.SHA256, rel))
		}
	}
	listLines = splitSortedLines(listLines)
	sort.Strings(shaLines)
	conffiles = splitSortedLines(conffiles)

	if err := writeAtomic(filepath.Join(dir, base+".list"), []byte(strings.Join(listLines, "\n")+"\n"), 0644); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, base+".sha256s"), []byte(strings.Join(shaLines, "\n")+"\n"), 0644); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, base+".conffiles"), []byte(strings.Join(conffiles, "\n")+"\n"), 0644); err != nil {
		return err
	}

	for _, hook := range flp.V1HookNames {
		_ = os.Remove(filepath.Join(dir, base+"."+hook))
	}
	for hook, script := range hooks {
		if err := writeAtomic(filepath.Join(dir, base+"."+hook), []byte(script), 0755); err != nil {
			return err
		}
	}
	return nil
}

// WriteResidualInfo rewrites the list/hash files for a package in config-files
// state. The remaining protected files and their directories stay recorded;
// hook files stay on disk for purge.
func WriteResidualInfo(cfg *config.Config, name, arch string, keepFiles []db.FileRecord, dirs []string) error {
	base := baseName(name, arch)
	dir := cfg.InfoDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	var listLines []string
	var shaLines []string
	var conffiles []string
	for _, f := range keepFiles {
		rel := relPath(f.Path)
		if rel == "" {
			continue
		}
		listLines = append(listLines, rel)
		conffiles = append(conffiles, absPath(f.Path))
		if f.SHA256 != "" {
			shaLines = append(shaLines, fmt.Sprintf("%s  %s", f.SHA256, rel))
		}
	}
	for _, d := range dirs {
		if rel := relPath(d); rel != "" && rel != "." {
			listLines = append(listLines, rel)
		}
	}
	listLines = splitSortedLines(listLines)
	conffiles = splitSortedLines(conffiles)
	sort.Strings(shaLines)
	if err := writeAtomic(filepath.Join(dir, base+".list"), []byte(strings.Join(listLines, "\n")+"\n"), 0644); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, base+".sha256s"), []byte(strings.Join(shaLines, "\n")+"\n"), 0644); err != nil {
		return err
	}
	if err := writeAtomic(filepath.Join(dir, base+".conffiles"), []byte(strings.Join(conffiles, "\n")+"\n"), 0644); err != nil {
		return err
	}
	return nil
}

// RemovePackageInfo removes every info file belonging to a package.
func RemovePackageInfo(cfg *config.Config, name, arch string) error {
	base := baseName(name, arch)
	dir := cfg.InfoDir()
	for _, suffix := range []string{".list", ".conffiles", ".sha256s"} {
		if err := os.Remove(filepath.Join(dir, base+suffix)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	for _, hook := range flp.V1HookNames {
		if err := os.Remove(filepath.Join(dir, base+"."+hook)); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}

func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			out = append(out, line)
		}
	}
	return out, scanner.Err()
}

func readSet(path string) (map[string]bool, error) {
	lines, err := readLines(path)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(lines))
	for _, line := range lines {
		set[line] = true
	}
	return set, nil
}

// ReadHashes reads <name>:<arch>.sha256s as relative-path -> sha256.
func ReadHashes(cfg *config.Config, name, arch string) (map[string]string, error) {
	lines, err := readLines(filepath.Join(cfg.InfoDir(), baseName(name, arch)+".sha256s"))
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(lines))
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		out[fields[1]] = fields[0]
	}
	return out, nil
}

// ReadPackageFiles reconstructs the package file list from .list/.sha256s/.conffiles.
func ReadPackageFiles(cfg *config.Config, name, arch string) ([]db.FileRecord, error) {
	base := baseName(name, arch)
	lines, err := readLines(filepath.Join(cfg.InfoDir(), base+".list"))
	if err != nil {
		return nil, err
	}
	hashes, err := ReadHashes(cfg, name, arch)
	if err != nil {
		return nil, err
	}
	confSet, err := readSet(filepath.Join(cfg.InfoDir(), base+".conffiles"))
	if err != nil {
		return nil, err
	}
	out := make([]db.FileRecord, 0, len(lines))
	for _, rel := range lines {
		rel = relPath(rel)
		if rel == "" {
			continue
		}
		full := filepath.Join(cfg.RootDir, filepath.FromSlash(rel))
		typ := "reg"
		var mode int64
		var size int64
		if st, err := os.Lstat(full); err == nil {
			mode = int64(st.Mode().Perm())
			size = st.Size()
			switch {
			case st.IsDir():
				typ = "dir"
				size = 0
			case st.Mode()&os.ModeSymlink != 0:
				typ = "sym"
				size = 0
			}
		}
		out = append(out, db.FileRecord{
			Path:     absPath(rel),
			Type:     typ,
			Mode:     mode,
			Size:     size,
			SHA256:   hashes[rel],
			IsConfig: confSet[absPath(rel)],
		})
	}
	return out, nil
}

// ReadConffiles reads <name>:<arch>.conffiles.
func ReadConffiles(cfg *config.Config, name, arch string) ([]string, error) {
	return readLines(filepath.Join(cfg.InfoDir(), baseName(name, arch)+".conffiles"))
}

// ReadHooks reads the v1 lifecycle hook files for a package.
func ReadHooks(cfg *config.Config, name, arch string) (map[string]string, error) {
	base := baseName(name, arch)
	hooks := make(map[string]string)
	for _, hook := range flp.V1HookNames {
		raw, err := os.ReadFile(filepath.Join(cfg.InfoDir(), base+"."+hook))
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, err
		}
		hooks[hook] = string(raw)
	}
	return hooks, nil
}

// FileOwnerLookup maps absolute logical file paths to their owning packages.
type FileOwnerLookup map[string][]db.FileOwner

// Owners returns the packages owning path.
func (l FileOwnerLookup) Owners(path string) []db.FileOwner {
	return l[absPath(path)]
}

// FindFileOwnersBatch scans every .list file once and returns owners for the
// requested paths. It avoids the O(files x installed_packages) rescans that
// calling FindFileOwners per file would cause.
func FindFileOwnersBatch(cfg *config.Config, paths []string) (FileOwnerLookup, error) {
	wanted := make(map[string]bool, len(paths))
	for _, p := range paths {
		if rel := relPath(absPath(p)); rel != "" && rel != "." {
			wanted[rel] = true
		}
	}
	out := make(FileOwnerLookup)
	if len(wanted) == 0 {
		return out, nil
	}
	entries, err := os.ReadDir(cfg.InfoDir())
	if err != nil {
		if os.IsNotExist(err) {
			return out, nil
		}
		return nil, err
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".list") {
			continue
		}
		base := strings.TrimSuffix(e.Name(), ".list")
		name, arch := base, ""
		if i := strings.LastIndex(base, ":"); i >= 0 {
			name, arch = base[:i], base[i+1:]
		}
		lines, err := readLines(filepath.Join(cfg.InfoDir(), e.Name()))
		if err != nil {
			return nil, err
		}
		for _, line := range lines {
			rel := relPath(line)
			if !wanted[rel] {
				continue
			}
			key := absPath(rel)
			out[key] = append(out[key], db.FileOwner{PkgName: name, PkgArch: arch})
		}
	}
	return out, nil
}

// FindFileOwners scans all .list files and returns packages owning absPath.
func FindFileOwners(cfg *config.Config, path string) ([]db.FileOwner, error) {
	lookup, err := FindFileOwnersBatch(cfg, []string{path})
	if err != nil {
		return nil, err
	}
	return lookup.Owners(path), nil
}

// DirRefCount returns the number of package .list files containing path.
func DirRefCount(cfg *config.Config, path string) (int, error) {
	owners, err := FindFileOwners(cfg, path)
	if err != nil {
		return 0, err
	}
	return len(owners), nil
}

// ---- transaction history ----

type TransactionItem struct {
	PkgName    string `json:"pkg_name"`
	PkgArch    string `json:"pkg_arch"`
	OldVersion string `json:"old_version,omitempty"`
	NewVersion string `json:"new_version,omitempty"`
	Action     string `json:"action"`
}

type FileAudit struct {
	PkgName string `json:"pkg_name"`
	PkgArch string `json:"pkg_arch"`
	Path    string `json:"path"`
	Action  string `json:"action"`
	State   string `json:"state"`
	SHA256  string `json:"sha256"`
}

type transactionRecord struct {
	ID        int64             `json:"id"`
	Timestamp int64             `json:"timestamp"`
	Success   bool              `json:"success"`
	Mode      string            `json:"mode"`
	Items     []TransactionItem `json:"items,omitempty"`
	Files     []FileAudit       `json:"files,omitempty"`
}

// AppendTransaction appends a transaction record to history.log and returns
// its transaction id.
func AppendTransaction(cfg *config.Config, mode string, items []TransactionItem, files []FileAudit) (int64, error) {
	id := int64(1)
	records, err := readTransactionRecords(cfg)
	if err != nil {
		return 0, err
	}
	for _, r := range records {
		if r.ID >= id {
			id = r.ID + 1
		}
	}
	rec := transactionRecord{
		ID:        id,
		Timestamp: time.Now().Unix(),
		Success:   true,
		Mode:      mode,
		Items:     items,
		Files:     files,
	}
	if err := os.MkdirAll(filepath.Dir(cfg.HistoryLogPath()), 0755); err != nil {
		return 0, err
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return 0, err
	}
	f, err := os.OpenFile(cfg.HistoryLogPath(), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		return 0, err
	}
	return id, nil
}

func readTransactionRecords(cfg *config.Config) ([]transactionRecord, error) {
	f, err := os.Open(cfg.HistoryLogPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	var out []transactionRecord
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec transactionRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		out = append(out, rec)
	}
	return out, scanner.Err()
}

// ListTransactions returns transaction history, newest first.
func ListTransactions(cfg *config.Config, limit int) ([]db.TxHistory, error) {
	records, err := readTransactionRecords(cfg)
	if err != nil {
		return nil, err
	}
	sort.Slice(records, func(i, j int) bool { return records[i].ID > records[j].ID })
	if limit > 0 && len(records) > limit {
		records = records[:limit]
	}
	out := make([]db.TxHistory, 0, len(records))
	for _, r := range records {
		out = append(out, db.TxHistory{ID: r.ID, Timestamp: r.Timestamp, Success: r.Success, Mode: r.Mode})
	}
	return out, nil
}

// ListTransactionFilesByTx returns file audit rows for one transaction.
func ListTransactionFilesByTx(cfg *config.Config, txid int64) ([]db.TransactionFileRecord, error) {
	records, err := readTransactionRecords(cfg)
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		if r.ID != txid {
			continue
		}
		out := make([]db.TransactionFileRecord, 0, len(r.Files))
		for _, f := range r.Files {
			out = append(out, db.TransactionFileRecord{
				TxID: txid, PkgName: f.PkgName, PkgArch: f.PkgArch,
				Path: f.Path, Action: f.Action, State: f.State, SHA256: f.SHA256,
			})
		}
		return out, nil
	}
	return nil, nil
}

// ---- pending triggers ----

func ListPendingTriggers(cfg *config.Config) ([]string, error) {
	return readLines(cfg.PendingTriggersPath())
}

func AddPendingTrigger(cfg *config.Config, name string) error {
	if name == "" {
		return nil
	}
	lines, err := readLines(cfg.PendingTriggersPath())
	if err != nil {
		return err
	}
	for _, line := range lines {
		if line == name {
			return nil
		}
	}
	lines = append(lines, name)
	return writeAtomic(cfg.PendingTriggersPath(), []byte(strings.Join(lines, "\n")+"\n"), 0644)
}

func ClearPendingTrigger(cfg *config.Config, name string) error {
	lines, err := readLines(cfg.PendingTriggersPath())
	if err != nil {
		return err
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if line != name {
			out = append(out, line)
		}
	}
	content := strings.Join(out, "\n")
	if content != "" {
		content += "\n"
	}
	return writeAtomic(cfg.PendingTriggersPath(), []byte(content), 0644)
}
