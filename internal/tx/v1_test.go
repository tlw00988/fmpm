package tx

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/flp"
	"github.com/flmpst/fmpm/internal/pkgfs"
	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

func makeV1TestDataTar(t *testing.T, files map[string]string, suffix string) []byte {
	t.Helper()
	var dataBuf bytes.Buffer
	var w io.WriteCloser
	switch suffix {
	case "gz":
		w = gzip.NewWriter(&dataBuf)
	case "zst":
		zw, err := zstd.NewWriter(&dataBuf)
		if err != nil {
			t.Fatal(err)
		}
		w = zw
	case "xz":
		xw, err := xz.NewWriter(&dataBuf)
		if err != nil {
			t.Fatal(err)
		}
		w = xw
	default:
		t.Fatalf("unsupported test payload compression %q", suffix)
	}
	dtw := tar.NewWriter(w)
	for name, content := range files {
		if err := dtw.WriteHeader(&tar.Header{
			Name: name, Mode: 0644, Size: int64(len(content)), Typeflag: tar.TypeReg, ModTime: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := dtw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := dtw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return dataBuf.Bytes()
}

func buildV1TestFLPCompression(t *testing.T, outPath string, meta flp.V1Meta, files, hooks map[string]string, prevent, suffix string) {
	t.Helper()
	data := makeV1TestDataTar(t, files, suffix)

	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	writeV1Entry := func(name string, data []byte, mode int64) {
		if err := tw.WriteHeader(&tar.Header{
			Name: name, Mode: mode, Size: int64(len(data)), Typeflag: tar.TypeReg, ModTime: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	meta.MetaVersion = 1
	metaJSON, _ := json.Marshal(meta)
	writeV1Entry("package.json", metaJSON, 0644)
	writeV1Entry("data.tar."+suffix, data, 0644)
	for name, script := range hooks {
		writeV1Entry(name, []byte(script), 0755)
	}
	if prevent != "" {
		writeV1Entry("prevent_file", []byte(prevent), 0644)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

func buildV1TestFLP(t *testing.T, outPath string, meta flp.V1Meta, files, hooks map[string]string, prevent string) {
	t.Helper()
	buildV1TestFLPCompression(t, outPath, meta, files, hooks, prevent, "gz")
}

func newTestEngine(t *testing.T) (*Engine, *db.DB, string) {
	t.Helper()
	tmp := t.TempDir()
	root := filepath.Join(tmp, "sysroot")
	cfg := config.Default(root)
	database, err := db.Open(cfg.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { database.Close() })
	return NewEngine(cfg, database), database, tmp
}

func TestV1InstallStoresHooksAndPreventFileRemoval(t *testing.T) {
	eng, database, tmp := newTestEngine(t)
	p := filepath.Join(tmp, "vdemo_1.0.0.flp")
	buildV1TestFLP(t, p, flp.V1Meta{
		Name: "vdemo", Version: "1.0.0", Architecture: "x86_64",
		License: "MIT",
	}, map[string]string{
		"usr/bin/vdemo":  "binary",
		"etc/vdemo.conf": "config\n",
	}, map[string]string{
		"pre_install": "#!/bin/sh\nexit 0\n",
		"pre_remove":  "#!/bin/sh\nexit 0\n",
	}, `["/etc/vdemo.conf","/etc/not-owned.conf"]`)

	if _, err := eng.InstallLocalArchives([]string{p}, InstallOptions{Manual: true}); err != nil {
		t.Fatalf("v1 install failed: %v", err)
	}
	conf := filepath.Join(eng.Cfg.RootDir, "etc", "vdemo.conf")
	bin := filepath.Join(eng.Cfg.RootDir, "usr", "bin", "vdemo")
	if _, err := os.Stat(conf); err != nil {
		t.Fatalf("config was not installed: %v", err)
	}
	hooks, err := pkgfs.ReadHooks(eng.Cfg, "vdemo", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if hooks["pre_install"] == "" || hooks["pre_remove"] == "" {
		t.Fatalf("v1 hooks were not persisted: %+v", hooks)
	}
	protected, err := pkgfs.ReadConffiles(eng.Cfg, "vdemo", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if len(protected) != 1 || protected[0] != "/etc/vdemo.conf" {
		t.Fatalf("prevent_file intersection not recorded correctly: %v", protected)
	}
	if recs := lastTransactionFiles(t, eng.Cfg); len(recs) == 0 {
		t.Fatalf("install transaction did not record released files")
	}

	if err := eng.RemovePackages([]RemoveTarget{{Name: "vdemo", Arch: "x86_64"}}); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
	if _, err := os.Stat(conf); err != nil {
		t.Fatalf("prevent_file-protected config should remain after remove: %v", err)
	}
	if _, err := os.Stat(bin); !os.IsNotExist(err) {
		t.Fatalf("package binary should be removed")
	}
	residual, err := database.GetPackage("vdemo", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if residual == nil || residual.Status != "config-files" {
		t.Fatalf("package should be in config-files state, got %+v", residual)
	}
	if recs := lastTransactionFiles(t, eng.Cfg); len(recs) == 0 {
		t.Fatalf("remove transaction did not record released/kept files")
	}

	// Reinstall and purge: prevent_file-protected config must now be deleted.
	if _, err := eng.InstallLocalArchives([]string{p}, InstallOptions{Manual: true, Overwrite: true}); err != nil {
		t.Fatalf("reinstall failed: %v", err)
	}
	if err := eng.RemovePackagesWithOptions([]RemoveTarget{{Name: "vdemo", Arch: "x86_64"}}, RemoveOptions{Purge: true}); err != nil {
		t.Fatalf("purge failed: %v", err)
	}
	if _, err := os.Stat(conf); !os.IsNotExist(err) {
		t.Fatalf("purge should delete protect_file/config files")
	}
	if _, err := os.Stat(bin); !os.IsNotExist(err) {
		t.Fatalf("purge should delete package binary")
	}
}

func TestV1RemoveDeletesReleasedFiles(t *testing.T) {
	eng, _, tmp := newTestEngine(t)
	p := filepath.Join(tmp, "vmod_1.0.0.flp")
	buildV1TestFLP(t, p, flp.V1Meta{
		Name: "vmod", Version: "1.0.0", Architecture: "x86_64",
	}, map[string]string{
		"usr/bin/vmod": "original",
	}, nil, "")

	if _, err := eng.InstallLocalArchives([]string{p}, InstallOptions{Manual: true}); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	target := filepath.Join(eng.Cfg.RootDir, "usr", "bin", "vmod")
	if err := os.WriteFile(target, []byte("user-changed"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := eng.RemovePackagesWithOptions([]RemoveTarget{{Name: "vmod", Arch: "x86_64"}}, RemoveOptions{Purge: true}); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("remove should delete released files")
	}
}

func lastTransactionFiles(t *testing.T, cfg *config.Config) []db.TransactionFileRecord {
	t.Helper()
	hist, err := pkgfs.ListTransactions(cfg, 1)
	if err != nil || len(hist) == 0 {
		t.Fatalf("no transaction history: %v", err)
	}
	recs, err := pkgfs.ListTransactionFilesByTx(cfg, hist[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func TestV1UpgradeConfigMerge(t *testing.T) {
	eng, _, tmp := newTestEngine(t)
	meta1 := flp.V1Meta{Name: "vup", Version: "1.0.0", Architecture: "x86_64"}
	meta2 := flp.V1Meta{Name: "vup", Version: "2.0.0", Architecture: "x86_64"}
	p1 := filepath.Join(tmp, "vup_1.0.0.flp")
	p2 := filepath.Join(tmp, "vup_2.0.0.flp")
	buildV1TestFLP(t, p1, meta1, map[string]string{
		"usr/bin/vup":        "v1",
		"etc/vup.conf":       "default-v1\n",
		"etc/vup-old.conf":   "old-protected\n",
		"usr/share/old":      "stale",
		"usr/share/userkeep": "original",
	}, map[string]string{"pre_install": "#!/bin/sh\nexit 0\n"}, `["/etc/vup.conf","/etc/vup-old.conf"]`)
	buildV1TestFLP(t, p2, meta2, map[string]string{
		"usr/bin/vup":  "v2",
		"etc/vup.conf": "default-v2\n",
	}, map[string]string{"post_upgrade": "#!/bin/sh\nexit 0\n"}, `["/etc/vup.conf"]`)

	if _, err := eng.InstallLocalArchives([]string{p1}, InstallOptions{Manual: true}); err != nil {
		t.Fatalf("install v1.0 failed: %v", err)
	}
	conf := filepath.Join(eng.Cfg.RootDir, "etc", "vup.conf")
	if err := os.WriteFile(conf, []byte("user-custom\n"), 0644); err != nil {
		t.Fatal(err)
	}
	userkeep := filepath.Join(eng.Cfg.RootDir, "usr", "share", "userkeep")
	if err := os.WriteFile(userkeep, []byte("user-edited"), 0644); err != nil {
		t.Fatal(err)
	}
	if notes, err := eng.InstallLocalArchives([]string{p2}, InstallOptions{Manual: true}); err != nil || len(notes) == 0 {
		t.Fatalf("v1 upgrade failed (err=%v notes=%v)", err, notes)
	}
	got, _ := os.ReadFile(conf)
	if string(got) != "user-custom\n" {
		t.Fatalf("user config overwritten: %q", string(got))
	}
	gotNew, err := os.ReadFile(conf + ".fmnew")
	if err != nil || string(gotNew) != "default-v2\n" {
		t.Fatalf("expected .fmnew with default-v2, got %q (err=%v)", string(gotNew), err)
	}
	if _, err := os.Stat(filepath.Join(eng.Cfg.RootDir, "usr", "share", "old")); !os.IsNotExist(err) {
		t.Fatalf("stale v1 file was not removed during upgrade")
	}
	if _, err := os.Stat(filepath.Join(eng.Cfg.RootDir, "etc", "vup-old.conf")); err != nil {
		t.Fatalf("old prevent_file-protected file should survive upgrade: %v", err)
	}
	if got, _ := os.ReadFile(userkeep); string(got) != "user-edited" {
		t.Fatalf("user-modified file should survive upgrade, got %q", string(got))
	}
	hooks, err := pkgfs.ReadHooks(eng.Cfg, "vup", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if hooks["post_upgrade"] == "" {
		t.Fatalf("new v1 hooks not stored on upgrade: %+v", hooks)
	}
	if hooks["pre_install"] != "" {
		t.Fatalf("old v1 hooks should be replaced on upgrade: %+v", hooks)
	}
}

func TestV1InstallSelectsZstdPayloadOverXz(t *testing.T) {
	eng, _, tmp := newTestEngine(t)
	p := filepath.Join(tmp, "vprio_1.0.0.flp")
	meta := flp.V1Meta{MetaVersion: 1, Name: "vprio", Version: "1.0.0", Architecture: "x86_64"}
	metaJSON, _ := json.Marshal(meta)
	xzPayload := makeV1TestDataTar(t, map[string]string{"usr/bin/vprio": "from-xz"}, "xz")
	zstPayload := makeV1TestDataTar(t, map[string]string{"usr/bin/vprio": "from-zst"}, "zst")

	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	write := func(name string, data []byte) {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(data)), Typeflag: tar.TypeReg, ModTime: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	write("package.json", metaJSON)
	write("data.tar.xz", xzPayload)
	write("data.tar.zst", zstPayload)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := eng.InstallLocalArchives([]string{p}, InstallOptions{Manual: true}); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(eng.Cfg.RootDir, "usr", "bin", "vprio"))
	if err != nil || string(got) != "from-zst" {
		t.Fatalf("expected zstd payload to win, got %q (err=%v)", string(got), err)
	}
}

func TestV1ZstdPayloadInstall(t *testing.T) {
	eng, _, tmp := newTestEngine(t)
	p := filepath.Join(tmp, "vzst_1.0.0.flp")
	buildV1TestFLPCompression(t, p, flp.V1Meta{
		Name: "vzst", Version: "1.0.0", Architecture: "x86_64",
	}, map[string]string{
		"usr/bin/vzst":  "zstd-payload",
		"etc/vzst.conf": "zstd-conf\n",
	}, nil, `["/etc/vzst.conf"]`, "zst")
	if _, err := eng.InstallLocalArchives([]string{p}, InstallOptions{Manual: true}); err != nil {
		t.Fatalf("install zstd-payload v1 package failed: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(eng.Cfg.RootDir, "usr", "bin", "vzst"))
	if err != nil || string(got) != "zstd-payload" {
		t.Fatalf("unexpected installed payload %q (err=%v)", string(got), err)
	}
}

func TestV1PurgeHookCreatesConfigFilesState(t *testing.T) {
	eng, database, tmp := newTestEngine(t)
	p := filepath.Join(tmp, "vhook_1.0.0.flp")
	buildV1TestFLP(t, p, flp.V1Meta{Name: "vhook", Version: "1.0.0", Architecture: "x86_64"},
		map[string]string{"usr/bin/vhook": "binary"},
		map[string]string{
			"pre_purge":  "#!/bin/sh\nexit 0\n",
			"post_purge": "#!/bin/sh\nexit 0\n",
		}, "")
	if _, err := eng.InstallLocalArchives([]string{p}, InstallOptions{Manual: true}); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	if err := eng.RemovePackages([]RemoveTarget{{Name: "vhook", Arch: "x86_64"}}); err != nil {
		t.Fatalf("remove failed: %v", err)
	}
	got, err := database.GetPackage("vhook", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.Status != "config-files" {
		t.Fatalf("pre_purge/post_purge should leave config-files state, got %+v", got)
	}
	if err := eng.RemovePackagesWithOptions([]RemoveTarget{{Name: "vhook", Arch: "x86_64"}}, RemoveOptions{Purge: true}); err != nil {
		t.Fatalf("purge failed: %v", err)
	}
	got, err = database.GetPackage("vhook", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("purge should delete residual package record, got %+v", got)
	}
}
