package tx

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/flmpst/fmpm/internal/flp"
)

func buildHardlinkTestFLP(t *testing.T, outPath string) {
	t.Helper()
	var dataBuf bytes.Buffer
	gw := gzip.NewWriter(&dataBuf)
	dtw := tar.NewWriter(gw)
	writeReg := func(name, content string) {
		t.Helper()
		if err := dtw.WriteHeader(&tar.Header{
			Name: name, Mode: 0755, Size: int64(len(content)), Typeflag: tar.TypeReg, ModTime: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := dtw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	writeLink := func(name, target string) {
		t.Helper()
		if err := dtw.WriteHeader(&tar.Header{
			Name: name, Mode: 0755, Typeflag: tar.TypeLink, Linkname: target, ModTime: time.Now(),
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Target before link, target after link, and a link to a link.
	writeReg("usr/bin/git", "git-binary")
	writeLink("usr/bin/git-receive-pack", "usr/bin/git")
	writeLink("usr/bin/later-link", "usr/bin/later-target")
	writeReg("usr/bin/later-target", "later-target-data")
	writeLink("usr/bin/git-upload-pack", "usr/bin/git-receive-pack")
	if err := dtw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	f, err := os.Create(outPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	meta := flp.V1Meta{MetaVersion: 1, Name: "hl", Version: "1.0.0", Architecture: "x86_64"}
	metaJSON, _ := json.Marshal(meta)
	if err := tw.WriteHeader(&tar.Header{Name: "package.json", Mode: 0644, Size: int64(len(metaJSON)), Typeflag: tar.TypeReg, ModTime: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(metaJSON); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "data.tar.gz", Mode: 0644, Size: int64(dataBuf.Len()), Typeflag: tar.TypeReg, ModTime: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(dataBuf.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestInstallHardlinksToStagedTargets(t *testing.T) {
	eng, _, tmp := newTestEngine(t)
	p := filepath.Join(tmp, "hl_1.0.0.flp")
	buildHardlinkTestFLP(t, p)

	if _, err := eng.InstallLocalArchives([]string{p}, InstallOptions{Manual: true}); err != nil {
		t.Fatalf("install with hardlinks failed: %v", err)
	}
	git := filepath.Join(eng.Cfg.RootDir, "usr/bin/git")
	for _, name := range []string{"usr/bin/git-receive-pack", "usr/bin/git-upload-pack"} {
		full := filepath.Join(eng.Cfg.RootDir, name)
		a, err := os.Stat(git)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.Stat(full)
		if err != nil {
			t.Fatalf("hardlink %s was not staged: %v", name, err)
		}
		if !os.SameFile(a, b) {
			t.Fatalf("%s is not hard-linked to usr/bin/git", name)
		}
	}
	a, err := os.Stat(filepath.Join(eng.Cfg.RootDir, "usr/bin/later-link"))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.Stat(filepath.Join(eng.Cfg.RootDir, "usr/bin/later-target"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(a, b) {
		t.Fatal("forward hardlink is not linked to its target")
	}
}
