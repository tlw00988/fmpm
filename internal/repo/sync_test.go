package repo

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/flmpst/fmpm/internal/config"
)

func TestParseV1PackagesIndex(t *testing.T) {
	raw := `[
  {
    "meta_version": 1,
    "name": "demo",
    "version": "1.2.3",
    "architecture": "x86_64",
    "description": "Demo",
    "license": "MIT",
    "builder": "ci",
    "homepage": "https://example.com",
    "dependencies": {"libfoo": ">=1.0 <2.0"},
    "breaks": {"olddemo": "<1.0"},
    "hash": {"sha256": "AABBCC"},
    "size": 1234
  }
]`
	idx, err := parseV1PackagesIndex([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(idx) != 1 {
		t.Fatalf("expected 1 package, got %d", len(idx))
	}
	p := idx[0]
	if p.Name != "demo" || p.Version != "1.2.3" || p.Arch != "x86_64" {
		t.Fatalf("bad entry: %+v", p)
	}
	if p.Filename != "demo_1.2.3.flp" || p.SHA256 != "aabbcc" || p.FileSize != 1234 {
		t.Fatalf("bad v1 download fields: %+v", p)
	}
	if p.Meta.MetaVersion != 1 || p.Meta.License != "MIT" {
		t.Fatalf("bad v1 meta conversion: %+v", p.Meta)
	}
	if len(p.Meta.Depends) != 1 || p.Meta.Depends[0] != "libfoo>=1.0 <2.0" {
		t.Fatalf("bad dependency conversion: %v", p.Meta.Depends)
	}
	if len(p.Meta.Conflicts) != 1 || p.Meta.Conflicts[0] != "olddemo<1.0" {
		t.Fatalf("bad conflict conversion: %v", p.Meta.Conflicts)
	}
}

func TestParseV1PackagesIndexRejectsUnsafeOrUnsignedEntries(t *testing.T) {
	if _, err := parseV1PackagesIndex([]byte(`[{"name":"a/b","version":"1","architecture":"x86_64","hash":{"sha256":"aa"}}]`)); err == nil || !strings.Contains(err.Error(), "illegal path") {
		t.Fatalf("expected illegal path error, got %v", err)
	}
	if _, err := parseV1PackagesIndex([]byte(`[{"name":"demo","version":"1","architecture":"x86_64","hash":{}}]`)); err == nil || !strings.Contains(err.Error(), "sha256") {
		t.Fatalf("expected sha256 error, got %v", err)
	}
}

func TestPackageURLByFormat(t *testing.T) {
	v1 := config.RepoConfig{Name: "main"}
	if got, want := PackageURL(v1, "https://mirror/", "x86_64", "demo_1.0.flp"), "https://mirror/packages/main/x86_64/demo_1.0.flp"; got != want {
		t.Fatalf("v1 URL = %q, want %q", got, want)
	}
}

func TestParseRepoMetadata(t *testing.T) {
	jsonPart := `{"repos":{"main":["x86_64"]},"sha256s":{"packages/main/x86_64/Packages.xz":"abc"}}`
	raw := []byte(jsonPart + "\n-----BEGIN PGP SIGNATURE-----\nFAKE\n-----END PGP SIGNATURE-----\n")
	meta, payloads, sig, err := parseRepoMetadata(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(meta.Repos["main"]) != 1 || meta.Repos["main"][0] != "x86_64" || meta.SHA256s["packages/main/x86_64/Packages.xz"] != "abc" {
		t.Fatalf("bad metadata: %+v", meta)
	}
	if len(payloads) == 0 || string(payloads[0]) != jsonPart {
		t.Fatalf("unexpected payload candidates: %q", payloads)
	}
	if !bytes.HasPrefix(sig, []byte("-----BEGIN PGP SIGNATURE-----")) {
		t.Fatalf("unexpected signature: %q", sig)
	}
	if got := metadataHash(meta, "packages/main/x86_64/Packages.xz"); got != "abc" {
		t.Fatalf("metadataHash = %q", got)
	}
}

func TestSyncRepoMetadataHashSkip(t *testing.T) {
	// Build a signed metadata and a Packages.xz payload, then serve both.
	entity, err := openpgp.NewEntity("FMPM Test", "", "test@example.com", nil)
	if err != nil {
		t.Fatal(err)
	}
	var pub bytes.Buffer
	aw, err := armor.Encode(&pub, "PGP PUBLIC KEY BLOCK", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := entity.Serialize(aw); err != nil {
		t.Fatal(err)
	}
	if err := aw.Close(); err != nil {
		t.Fatal(err)
	}

	idxEntry := map[string]any{
		"meta_version": 1, "name": "demo", "version": "1.0.0", "architecture": "x86_64",
		"hash": map[string]string{"sha256": "deadbeef"}, "size": 1,
	}
	idxJSON, _ := json.Marshal([]map[string]any{idxEntry})
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(idxJSON); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	indexBytes := gz.Bytes()
	indexHash := sha256.Sum256(indexBytes)
	metaJSON, _ := json.Marshal(RepoMetadata{
		Repos:   map[string][]string{"main": {"x86_64"}},
		SHA256s: map[string]string{"packages/main/x86_64/Packages.xz": hex.EncodeToString(indexHash[:])},
	})
	var sig bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&sig, entity, bytes.NewReader(metaJSON), nil); err != nil {
		t.Fatal(err)
	}
	metadata := append(append([]byte{}, metaJSON...), '\n')
	metadata = append(metadata, sig.Bytes()...)

	var indexRequests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/metadata":
			w.Write(metadata)
		case "/packages/main/x86_64/Packages.xz":
			atomic.AddInt32(&indexRequests, 1)
			w.Write(indexBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	root := t.TempDir()
	cfg := config.Default(root)
	keyDir := cfg.KeyringsDir()
	if err := os.MkdirAll(keyDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keyDir, "test.asc"), pub.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	rc := config.RepoConfig{
		Name: "main", Priority: 50, Enabled: true,
		Arches:  []string{"x86_64", "i386"},
		Mirrors: []string{srv.URL},
	}
	if err := SyncRepo(cfg, rc); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if got := atomic.LoadInt32(&indexRequests); got != 1 {
		t.Fatalf("index requests after first sync = %d, want 1", got)
	}
	raw, err := os.ReadFile(PackagesIndexPath(cfg, "main", "x86_64"))
	if err != nil || !bytes.Equal(raw, indexBytes) {
		t.Fatalf("raw Packages.xz not saved correctly: %v", err)
	}
	rf, err := LoadRepoIndex(cfg, "main")
	if err != nil || rf == nil || len(rf.Packages) != 1 {
		t.Fatalf("repo index not saved: %+v, %v", rf, err)
	}

	// A second sync must reuse the local Packages.xz and skip the index download.
	if err := SyncRepo(cfg, rc); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if got := atomic.LoadInt32(&indexRequests); got != 1 {
		t.Fatalf("index requests after second sync = %d, want 1", got)
	}
}
