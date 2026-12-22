package tx

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flmpst/fmpm/internal/flp"
)

func TestDBOnlyBootstrapDoesNotWriteFiles(t *testing.T) {
	eng, _, tmp := newTestEngine(t)
	p := filepath.Join(tmp, "base_1.0.0.flp")
	buildV1TestFLP(t, p, flp.V1Meta{
		Name: "base", Version: "1.0.0", Architecture: "x86_64",
	}, map[string]string{"usr/bin/base": "bin"}, nil, "")

	if _, err := eng.InstallLocalArchives([]string{p}, InstallOptions{DBOnly: true, Manual: true}); err != nil {
		t.Fatalf("db-only failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(eng.Cfg.RootDir, "usr", "bin", "base")); !os.IsNotExist(err) {
		t.Fatalf("db-only should not write files to disk")
	}
}

func TestCrashRecoveryRollsBackUncommittedJournal(t *testing.T) {
	eng, _, _ := newTestEngine(t)
	targetFile := filepath.Join(eng.Cfg.RootDir, "etc", "critical.conf")
	_ = os.MkdirAll(filepath.Dir(targetFile), 0755)
	_ = os.WriteFile(targetFile, []byte("new-half-written"), 0644)
	bakFile := targetFile + ".fmpm-old.tx-crash"
	_ = os.WriteFile(bakFile, []byte("original-good"), 0644)

	j := &Journal{
		TxID:        "tx-crash",
		StartedAt:   time.Now().Unix(),
		DBCommitted: false,
		Entries: []JournalEntry{
			{FinalPath: targetFile, BackupPath: bakFile},
		},
	}
	if err := eng.writeJournal(j); err != nil {
		t.Fatal(err)
	}
	msg, err := eng.Recover()
	if err != nil {
		t.Fatalf("Recover failed: %v", err)
	}
	if !strings.Contains(msg, "rolled back") {
		t.Fatalf("expected rollback message, got %q", msg)
	}
	restored, _ := os.ReadFile(targetFile)
	if string(restored) != "original-good" {
		t.Fatalf("expected original-good restored, got %q", string(restored))
	}
}

func TestFileOwnedByAnotherPackageIsRejected(t *testing.T) {
	eng, _, tmp := newTestEngine(t)
	p1 := filepath.Join(tmp, "a_1.0.0.flp")
	p2 := filepath.Join(tmp, "b_1.0.0.flp")
	buildV1TestFLP(t, p1, flp.V1Meta{Name: "a", Version: "1.0.0", Architecture: "x86_64"},
		map[string]string{"usr/bin/shared": "from-a"}, nil, "")
	buildV1TestFLP(t, p2, flp.V1Meta{Name: "b", Version: "1.0.0", Architecture: "x86_64"},
		map[string]string{"usr/bin/shared": "from-b"}, nil, "")

	if _, err := eng.InstallLocalArchives([]string{p1}, InstallOptions{Manual: true}); err != nil {
		t.Fatalf("install a failed: %v", err)
	}
	if _, err := eng.InstallLocalArchives([]string{p2}, InstallOptions{Manual: true}); err == nil || !strings.Contains(err.Error(), "already owned") {
		t.Fatalf("expected file conflict rejection, got %v", err)
	}
	// The original owner's file must remain untouched.
	got, err := os.ReadFile(filepath.Join(eng.Cfg.RootDir, "usr", "bin", "shared"))
	if err != nil || string(got) != "from-a" {
		t.Fatalf("owner file was changed: %q (err=%v)", string(got), err)
	}
}
