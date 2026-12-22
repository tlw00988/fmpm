package pkgfs

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/flp"
)

func TestInfoFilesLayoutAndPermissions(t *testing.T) {
	cfg := config.Default(t.TempDir())
	files := []flp.ManifestEntry{
		{Path: "/usr/bin", Type: "dir"},
		{Path: "/usr/bin/foo", Type: "reg", Size: 3, SHA256: "abc"},
		{Path: "/etc/foo.conf", Type: "reg", Size: 3, SHA256: "def"},
		{Path: "/usr/lib/libx.so.1", Type: "sym", LinkTarget: "libx.so.2"},
	}
	conffiles := []string{"/etc/foo.conf"}
	hooks := map[string]string{"pre_install": "#!/bin/sh\nexit 0\n", "pre_purge": "#!/bin/sh\nexit 1\n"}
	if err := WritePackageInfo(cfg, "foo", "x86_64", files, conffiles, hooks); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(cfg.InfoDir(), "foo:x86_64")
	for _, suffix := range []string{".list", ".conffiles", ".sha256s"} {
		st, err := os.Stat(base + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0644 {
			t.Fatalf("%s mode = %o, want 644", suffix, st.Mode().Perm())
		}
	}
	for _, hook := range []string{"pre_install", "pre_purge"} {
		st, err := os.Stat(base + "." + hook)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0755 {
			t.Fatalf("%s mode = %o, want 755", hook, st.Mode().Perm())
		}
	}

	list, _ := os.ReadFile(base + ".list")
	wantList := "etc/foo.conf\nusr/bin\nusr/bin/foo\nusr/lib/libx.so.1\n"
	if string(list) != wantList {
		t.Fatalf(".list = %q, want %q", string(list), wantList)
	}
	conf, _ := os.ReadFile(base + ".conffiles")
	if string(conf) != "/etc/foo.conf\n" {
		t.Fatalf(".conffiles = %q", string(conf))
	}
	sha, _ := os.ReadFile(base + ".sha256s")
	if !strings.Contains(string(sha), "abc  usr/bin/foo") || !strings.Contains(string(sha), "def  etc/foo.conf") {
		t.Fatalf(".sha256s = %q", string(sha))
	}

	readHooks, err := ReadHooks(cfg, "foo", "x86_64")
	if err != nil || readHooks["pre_install"] == "" || readHooks["pre_purge"] == "" {
		t.Fatalf("ReadHooks = %+v, %v", readHooks, err)
	}
	readConf, err := ReadConffiles(cfg, "foo", "x86_64")
	if err != nil || len(readConf) != 1 || readConf[0] != "/etc/foo.conf" {
		t.Fatalf("ReadConffiles = %+v, %v", readConf, err)
	}
	// Create the actual installed files so type inference matches a real system.
	for _, d := range []string{"usr/bin", "etc", "usr/lib"} {
		if err := os.MkdirAll(filepath.Join(cfg.RootDir, d), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(cfg.RootDir, "usr/bin/foo"), []byte("abc"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfg.RootDir, "etc/foo.conf"), []byte("def"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("libx.so.2", filepath.Join(cfg.RootDir, "usr/lib/libx.so.1")); err != nil {
		t.Fatal(err)
	}
	readFiles, err := ReadPackageFiles(cfg, "foo", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	types := make(map[string]string)
	for _, f := range readFiles {
		types[f.Path] = f.Type
	}
	if types["/usr/bin"] != "dir" || types["/usr/bin/foo"] != "reg" || types["/usr/lib/libx.so.1"] != "sym" {
		t.Fatalf("bad reconstructed types: %+v", types)
	}
	owners, err := FindFileOwners(cfg, "/usr/bin/foo")
	if err != nil || len(owners) != 1 || owners[0].PkgName != "foo" || owners[0].PkgArch != "x86_64" {
		t.Fatalf("FindFileOwners = %+v, %v", owners, err)
	}
	lookup, err := FindFileOwnersBatch(cfg, []string{"/usr/bin/foo", "/usr/bin", "/not/owned"})
	if err != nil {
		t.Fatal(err)
	}
	if got := lookup.Owners("/usr/bin/foo"); len(got) != 1 || got[0].PkgName != "foo" {
		t.Fatalf("FindFileOwnersBatch foo = %+v", got)
	}
	if got := lookup.Owners("/usr/bin"); len(got) != 1 || got[0].PkgName != "foo" {
		t.Fatalf("FindFileOwnersBatch dir = %+v", got)
	}
	if got := lookup.Owners("/not/owned"); len(got) != 0 {
		t.Fatalf("FindFileOwnersBatch unowned = %+v", got)
	}
	refs, err := DirRefCount(cfg, "/usr/bin")
	if err != nil || refs != 1 {
		t.Fatalf("DirRefCount = %d, %v", refs, err)
	}
}

func TestResidualInfoAndRemovePackageInfo(t *testing.T) {
	cfg := config.Default(t.TempDir())
	keep := []db.FileRecord{{Path: "/etc/foo.conf", Type: "reg", SHA256: "def"}}
	if err := WriteResidualInfo(cfg, "foo", "x86_64", keep, []string{"/usr/lib", "/etc"}); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(cfg.InfoDir(), "foo:x86_64")
	list, _ := os.ReadFile(base + ".list")
	if string(list) != "etc\netc/foo.conf\nusr/lib\n" {
		t.Fatalf("residual .list = %q", string(list))
	}
	conf, _ := os.ReadFile(base + ".conffiles")
	if string(conf) != "/etc/foo.conf\n" {
		t.Fatalf("residual .conffiles = %q", string(conf))
	}
	if err := RemovePackageInfo(cfg, "foo", "x86_64"); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{".list", ".conffiles", ".sha256s"} {
		if _, err := os.Stat(base + suffix); !os.IsNotExist(err) {
			t.Fatalf("expected %s removed", suffix)
		}
	}
}

func TestHistoryLogAndPendingTriggers(t *testing.T) {
	cfg := config.Default(t.TempDir())
	items := []TransactionItem{{PkgName: "foo", PkgArch: "x86_64", NewVersion: "1.0", Action: "INSTALL"}}
	audits := []FileAudit{{PkgName: "foo", PkgArch: "x86_64", Path: "/usr/bin/foo", Action: "released", State: "installed", SHA256: "abc"}}
	id1, err := AppendTransaction(cfg, "root", items, audits)
	if err != nil {
		t.Fatal(err)
	}
	id2, err := AppendTransaction(cfg, "root", items, nil)
	if err != nil {
		t.Fatal(err)
	}
	if id1 != 1 || id2 != 2 {
		t.Fatalf("ids = %d, %d", id1, id2)
	}
	hist, err := ListTransactions(cfg, 10)
	if err != nil || len(hist) != 2 || hist[0].ID != 2 {
		t.Fatalf("history = %+v, %v", hist, err)
	}
	recs, err := ListTransactionFilesByTx(cfg, 1)
	if err != nil || len(recs) != 1 || recs[0].Path != "/usr/bin/foo" || recs[0].SHA256 != "abc" {
		t.Fatalf("file audit = %+v, %v", recs, err)
	}

	if err := AddPendingTrigger(cfg, "ldconfig"); err != nil {
		t.Fatal(err)
	}
	if err := AddPendingTrigger(cfg, "ldconfig"); err != nil {
		t.Fatal(err)
	}
	pending, err := ListPendingTriggers(cfg)
	if err != nil || len(pending) != 1 || pending[0] != "ldconfig" {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	if err := ClearPendingTrigger(cfg, "ldconfig"); err != nil {
		t.Fatal(err)
	}
	pending, _ = ListPendingTriggers(cfg)
	if len(pending) != 0 {
		t.Fatalf("expected empty pending triggers, got %+v", pending)
	}
}
