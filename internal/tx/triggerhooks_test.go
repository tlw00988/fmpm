package tx

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/flp"
	"github.com/flmpst/fmpm/internal/pkgfs"
)

func TestMatchedPathTriggers(t *testing.T) {
	decls := []string{"named", "/usr/trigger2", "/etc/demo.conf", "/usr/trigger20", "/"}
	got := matchedPathTriggers(decls, []string{"/usr/trigger2/a", "/etc/demo.conf"})
	want := []string{"/usr/trigger2", "/etc/demo.conf", "/"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("matched path triggers = %v, want %v", got, want)
	}
}

func TestMatchedRequestedTriggers(t *testing.T) {
	got := matchedRequestedTriggers([]string{"a", "/usr/trigger2", "b", "a"}, []string{"b", "a"})
	if want := "a,b"; strings.Join(got, ",") != want {
		t.Fatalf("matched requested triggers = %v, want %s", got, want)
	}
}

func TestTriggerHookReceivesArguments(t *testing.T) {
	out := filepath.Join(t.TempDir(), "args.txt")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + out + "\n"
	cfg := config.Default("/")
	if err := runHookScript(cfg, "demo:x86_64", flp.V1TriggerHookName, script, "trigger1", "/usr/trigger2"); err != nil {
		t.Fatalf("runHookScript: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read hook output: %v", err)
	}
	if got, want := string(raw), "trigger1\n/usr/trigger2\n"; got != want {
		t.Fatalf("trigger args = %q, want %q", got, want)
	}
}

func TestV1InstallStoresTriggersAndScript(t *testing.T) {
	eng, database, tmp := newTestEngine(t)
	p := filepath.Join(tmp, "vtrig_1.0.0.flp")
	buildV1TestFLP(t, p, flp.V1Meta{
		Name: "vtrig", Version: "1.0.0", Architecture: "x86_64",
		Triggers: []string{"trigger1", "/usr/trigger2"},
	}, map[string]string{
		"usr/share/vtrig/data": "data",
	}, map[string]string{
		"trigger": "#!/bin/sh\necho \"$@\"\n",
	}, "")

	if _, err := eng.InstallLocalArchives([]string{p}, InstallOptions{Manual: true}); err != nil {
		t.Fatalf("v1 install failed: %v", err)
	}
	hooks, err := pkgfs.ReadHooks(eng.Cfg, "vtrig", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if hooks[flp.V1TriggerHookName] == "" {
		t.Fatalf("trigger hook was not persisted: %+v", hooks)
	}
	rec, err := database.GetPackage("vtrig", "x86_64")
	if err != nil {
		t.Fatal(err)
	}
	if rec == nil {
		t.Fatal("package record missing")
	}
	var meta flp.Meta
	if err := json.Unmarshal([]byte(rec.MetaJSON), &meta); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(meta.Triggers, ","); got != "trigger1,/usr/trigger2" {
		t.Fatalf("stored triggers = %q", got)
	}
}

func TestDispatchPathTriggersBatchesNames(t *testing.T) {
	out := filepath.Join(t.TempDir(), "args.txt")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + out + "\n"
	cfg := config.Default("/")
	regs := []packagedTrigger{{
		pkgName:  "demo",
		pkgArch:  "x86_64",
		triggers: []string{"named", "/usr/trigger2", "/etc/demo.conf"},
		script:   script,
	}}
	dispatchPathTriggers(cfg, regs, []string{"/usr/trigger2/a", "/etc/demo.conf"})
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatalf("read trigger output: %v", err)
	}
	if got, want := string(raw), "/usr/trigger2\n/etc/demo.conf\n"; got != want {
		t.Fatalf("batched trigger args = %q, want %q", got, want)
	}
}
