package flp

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
	"github.com/ulikunitz/xz"
)

func writeTarFile(t *testing.T, tw *tar.Writer, name string, data []byte, mode int64) {
	t.Helper()
	if err := tw.WriteHeader(&tar.Header{
		Name: name, Mode: mode, Size: int64(len(data)), Typeflag: tar.TypeReg, ModTime: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(data); err != nil {
		t.Fatal(err)
	}
}

func makeV1DataTar(t *testing.T, files map[string]string, suffix string) []byte {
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
		writeTarFile(t, dtw, name, []byte(content), 0644)
	}
	if err := dtw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return dataBuf.Bytes()
}

func buildV1ArchiveCompression(t *testing.T, out string, meta V1Meta, files map[string]string, hooks map[string]string, prevent, suffix string) {
	t.Helper()
	data := makeV1DataTar(t, files, suffix)

	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	tw := tar.NewWriter(f)
	metaJSON, _ := json.Marshal(meta)
	writeTarFile(t, tw, "package.json", metaJSON, 0644)
	writeTarFile(t, tw, "data.tar."+suffix, data, 0644)
	for name, script := range hooks {
		writeTarFile(t, tw, name, []byte(script), 0755)
	}
	if prevent != "" {
		writeTarFile(t, tw, "prevent_file", []byte(prevent), 0644)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
}

func buildV1Archive(t *testing.T, out string, meta V1Meta, files map[string]string, hooks map[string]string, prevent string) {
	t.Helper()
	buildV1ArchiveCompression(t, out, meta, files, hooks, prevent, "gz")
}

func TestReadV1PackageInfo(t *testing.T) {
	tmp := t.TempDir()
	p := filepath.Join(tmp, "demo_1.0.0.flp")
	buildV1Archive(t, p, V1Meta{
		MetaVersion:  1,
		Name:         "demo",
		Version:      "1.0.0",
		Architecture: "x86_64",
		Description:  "demo package",
		License:      "MIT",
		Builder:      "tester",
		Homepage:     "https://example.com",
		Dependencies: map[string]string{"libfoo": ">=1.0.0 <2.0.0", "libbar": ""},
		Breaks:       map[string]string{"oldpkg": "<1.0"},
	}, map[string]string{
		"usr/bin/demo":   "binary",
		"etc/demo.conf":  "config",
		"usr/share/demo": "doc",
	}, map[string]string{
		"pre_install": "#!/bin/sh\nexit 0\n",
	}, `["/etc/demo.conf","/etc/not-in-package.conf"]`)

	info, err := ReadPackageInfo(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Meta.MetaVersion != 1 || info.Meta.Name != "demo" || info.Meta.Version != "1.0.0" || info.Meta.Arch != "x86_64" {
		t.Fatalf("bad meta: %+v", info.Meta)
	}
	if info.Meta.License != "MIT" || info.Meta.Builder != "tester" {
		t.Fatalf("bad metadata mapping: %+v", info.Meta)
	}
	if len(info.Meta.Depends) != 2 {
		t.Fatalf("expected 2 dependencies, got %v", info.Meta.Depends)
	}
	if !strings.Contains(strings.Join(info.Meta.Depends, ";"), "libfoo>=1.0.0 <2.0.0") {
		t.Fatalf("dependency constraint was not preserved: %v", info.Meta.Depends)
	}
	if len(info.Meta.Conflicts) != 1 || info.Meta.Conflicts[0] != "oldpkg<1.0" {
		t.Fatalf("bad conflicts: %v", info.Meta.Conflicts)
	}
	if len(info.Meta.Backup) != 1 || info.Meta.Backup[0] != "/etc/demo.conf" {
		t.Fatalf("bad prevent_file mapping: %v", info.Meta.Backup)
	}
	if info.Hooks["pre_install"] == "" {
		t.Fatalf("pre_install hook not read")
	}
	if _, ok := info.Hooks["prevent_file"]; ok {
		t.Fatalf("prevent_file must not be treated as a hook")
	}
	if len(info.Files) != 3 {
		t.Fatalf("expected 3 manifest entries, got %+v", info.Files)
	}
	wantSum := sha256.Sum256([]byte("binary"))
	hexSum := hex.EncodeToString(wantSum[:])
	found := false
	for _, f := range info.Files {
		if f.Path == "/usr/bin/demo" {
			found = true
			if f.Type != "reg" || f.SHA256 != hexSum || f.Size != int64(len("binary")) {
				t.Fatalf("bad manifest entry: %+v", f)
			}
		}
	}
	if !found {
		t.Fatalf("manifest missing /usr/bin/demo: %+v", info.Files)
	}
	expectedSize := int64(len("binary") + len("config") + len("doc"))
	if info.Meta.InstallSize != expectedSize {
		t.Fatalf("expected install_size %d, got %d", expectedSize, info.Meta.InstallSize)
	}
}

func TestReadV1PayloadCompressionsAndOrder(t *testing.T) {
	if got, want := strings.Join(V1DataTarSuffixes, ","), "zst,xz,bz2,gz"; got != want {
		t.Fatalf("v1 payload compression order = %q, want %q", got, want)
	}
	for _, suffix := range []string{"xz", "gz", "zst"} {
		t.Run(suffix, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "demo_1.0.0.flp")
			buildV1ArchiveCompression(t, p, V1Meta{
				Name: "demo", Version: "1.0.0", Architecture: "x86_64",
			}, map[string]string{
				"usr/bin/demo":  "payload",
				"etc/demo.conf": "conf",
			}, nil, "", suffix)
			info, err := ReadPackageInfo(p)
			if err != nil {
				t.Fatalf("ReadPackageInfo with data.tar.%s: %v", suffix, err)
			}
			if len(info.Files) != 2 {
				t.Fatalf("unexpected package info for data.tar.%s: files=%v", suffix, info.Files)
			}
			if info.Meta.InstallSize != int64(len("payload")+len("conf")) {
				t.Fatalf("unexpected install size for data.tar.%s: %d", suffix, info.Meta.InstallSize)
			}
		})
	}
}

func TestReadV1SelectsHighestPriorityPayload(t *testing.T) {
	p := filepath.Join(t.TempDir(), "prio_1.0.0.flp")
	meta := V1Meta{Name: "prio", Version: "1.0.0", Architecture: "x86_64"}
	// The xz entry is deliberately corrupt: it must never be read because a
	// higher-priority zstd payload exists.
	xzPayload := []byte("not an xz stream")
	zstPayload := makeV1DataTar(t, map[string]string{"usr/bin/prio": "from-zst"}, "zst")

	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	metaJSON, _ := json.Marshal(meta)
	writeTarFile(t, tw, "package.json", metaJSON, 0644)
	// Deliberately put xz before zst: priority, not archive order, must win.
	writeTarFile(t, tw, "data.tar.xz", xzPayload, 0644)
	writeTarFile(t, tw, "data.tar.zst", zstPayload, 0644)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	info, err := ReadPackageInfo(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.PayloadEntry != "data.tar.zst" {
		t.Fatalf("expected zstd payload to win, got %q", info.PayloadEntry)
	}
	sum := sha256.Sum256([]byte("from-zst"))
	want := hex.EncodeToString(sum[:])
	found := false
	for _, f := range info.Files {
		if f.Path == "/usr/bin/prio" {
			found = true
			if f.SHA256 != want {
				t.Fatalf("selected payload digest = %s, want %s", f.SHA256, want)
			}
		}
	}
	if !found {
		t.Fatalf("manifest missing /usr/bin/prio: %+v", info.Files)
	}
}

func TestReadV1SelectsBzip2Payload(t *testing.T) {
	const fixture = "QlpoOTFBWSZTWXYEaAYAAIH7hMEAAEhAAP+ABAB2J94wAACACCAAdBqZTTajQGEA00yCUFNAAAAA5+3md0EDKACIVwFuGcoVEQGUbll4e8gJixRgiDyhYYgGBZRwC0YtEMOYFhzpbcFQR6p5Kc6tpUNB6/UqjxapSgPxdyRThQkHYEaAYA=="
	payload, err := base64.StdEncoding.DecodeString(fixture)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "bz_1.0.0.flp")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(f)
	meta := V1Meta{MetaVersion: 1, Name: "bz", Version: "1.0.0", Architecture: "x86_64"}
	metaJSON, _ := json.Marshal(meta)
	writeTarFile(t, tw, "package.json", metaJSON, 0644)
	writeTarFile(t, tw, "data.tar.bz2", payload, 0644)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := ReadPackageInfo(p)
	if err != nil {
		t.Fatalf("ReadPackageInfo with data.tar.bz2: %v", err)
	}
	if info.PayloadEntry != "data.tar.bz2" {
		t.Fatalf("selected payload = %q", info.PayloadEntry)
	}
	if len(info.Files) != 1 || info.Files[0].Path != "/usr/bin/demo" {
		t.Fatalf("unexpected bzip2 manifest: %+v", info.Files)
	}
	sum := sha256.Sum256([]byte("payload"))
	if info.Files[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("unexpected bzip2 payload digest: %+v", info.Files[0])
	}
}

func TestParsePreventFileFormatsAndConstraints(t *testing.T) {
	for _, raw := range []string{
		`["/etc/a.conf","etc/b.conf","./usr/share/c"]`,
		"[\"/etc/a.conf\",\"etc/b.conf\",\"./usr/share/c\"]",
		"/etc/a.conf\netc/b.conf\n./usr/share/c\n",
	} {
		got := ParsePreventFile(raw)
		want := []string{"/etc/a.conf", "/etc/b.conf", "/usr/share/c"}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("ParsePreventFile(%q) = %v, want %v", raw, got, want)
		}
	}

	cases := map[string]string{
		"^1.2.3": ">=1.2.3 <2.0.0",
		"~1.2.3": ">=1.2.3 <1.3.0",
		"1.2.x":  ">=1.2.0 <1.3.0",
		"=1.2.3": "=1.2.3",
		"2.0":    "==2.0",
		"*":      "",
	}
	for input, want := range cases {
		got := strings.Join(translateV1Tokens(input), " ")
		if got != want {
			t.Fatalf("translateV1Tokens(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestReadV1TriggersAndTriggerHook(t *testing.T) {
	p := filepath.Join(t.TempDir(), "demo_1.0.0.flp")
	buildV1Archive(t, p, V1Meta{
		MetaVersion:  1,
		Name:         "demo",
		Version:      "1.0.0",
		Architecture: "x86_64",
		Triggers:     []string{"trigger1", "/usr/trigger2/", "trigger1", ""},
	}, map[string]string{
		"usr/share/demo/data": "data",
	}, map[string]string{
		"trigger": "#!/bin/sh\necho \"$@\"\n",
	}, "")

	info, err := ReadPackageInfo(p)
	if err != nil {
		t.Fatalf("ReadPackageInfo: %v", err)
	}
	if got, want := strings.Join(info.Meta.Triggers, ","), "trigger1,/usr/trigger2"; got != want {
		t.Fatalf("normalized triggers = %q, want %q", got, want)
	}
	if info.Hooks[V1TriggerHookName] == "" {
		t.Fatalf("trigger hook was not read")
	}
	if !IsV1HookName(V1TriggerHookName) {
		t.Fatalf("%q must be recognized as a v1 hook", V1TriggerHookName)
	}
}
