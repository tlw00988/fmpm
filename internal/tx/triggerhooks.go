package tx

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"strings"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/db"
	"github.com/flmpst/fmpm/internal/flp"
	"github.com/flmpst/fmpm/internal/pkgfs"
)

// packagedTrigger is an installed package's v1 trigger registration: its
// declared trigger names and the fixed trigger script shipped beside
// package.json.
type packagedTrigger struct {
	pkgName  string
	pkgArch  string
	triggers []string
	script   string
}

// installedPackagedTriggers loads trigger registrations from packages that
// are currently in the installed state. Packages in config-files state no
// longer register triggers.
func (e *Engine) installedPackagedTriggers() ([]packagedTrigger, error) {
	pkgs, err := e.DB.ListInstalledPackages()
	if err != nil {
		return nil, err
	}
	out := make([]packagedTrigger, 0)
	for _, p := range pkgs {
		var meta flp.Meta
		if err := json.Unmarshal([]byte(p.MetaJSON), &meta); err != nil {
			return nil, fmt.Errorf("parse metadata of %s:%s: %w", p.Name, p.Arch, err)
		}
		triggers := flp.NormalizeTriggers(meta.Triggers)
		if len(triggers) == 0 {
			continue
		}
		hooks, err := pkgfs.ReadHooks(e.Cfg, p.Name, p.Arch)
		if err != nil {
			return nil, err
		}
		script := hooks[flp.V1TriggerHookName]
		if strings.TrimSpace(script) == "" {
			continue
		}
		out = append(out, packagedTrigger{
			pkgName:  p.Name,
			pkgArch:  p.Arch,
			triggers: triggers,
			script:   script,
		})
	}
	return out, nil
}

// triggerPathMatches reports whether touchedPath is the declared trigger path
// itself or lies beneath it. Declared file triggers therefore also behave as
// directory triggers for their children.
func triggerPathMatches(trigger, touchedPath string) bool {
	trigger = path.Clean(trigger)
	touchedPath = path.Clean(touchedPath)
	if trigger == "/" {
		return strings.HasPrefix(touchedPath, "/")
	}
	return touchedPath == trigger || strings.HasPrefix(touchedPath, trigger+"/")
}

// matchedPathTriggers returns the "/..." declarations of one package that are
// satisfied by any touched path, in declaration order.
func matchedPathTriggers(declarations, touchedPaths []string) []string {
	var out []string
	seen := make(map[string]bool, len(declarations))
	for _, decl := range declarations {
		if !strings.HasPrefix(decl, "/") || seen[decl] {
			continue
		}
		for _, touched := range touchedPaths {
			if triggerPathMatches(decl, touched) {
				out = append(out, decl)
				seen[decl] = true
				break
			}
		}
	}
	return out
}

// matchedRequestedTriggers returns the declarations of one package that appear
// in the requested trigger names, in declaration order.
func matchedRequestedTriggers(declarations, requested []string) []string {
	wanted := make(map[string]bool, len(requested))
	for _, name := range requested {
		wanted[name] = true
	}
	var out []string
	seen := make(map[string]bool, len(declarations))
	for _, decl := range declarations {
		if wanted[decl] && !seen[decl] {
			out = append(out, decl)
			seen[decl] = true
		}
	}
	return out
}

// runPathTriggers dispatches automatic path triggers for all installed
// packages after an install, upgrade or removal transaction. Named triggers
// are only fired by trigger-run.
func (e *Engine) runPathTriggers(touchedPaths []string) {
	regs, err := e.installedPackagedTriggers()
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: load package trigger hooks: %v\n", err)
		return
	}
	dispatchPathTriggers(e.Cfg, regs, touchedPaths)
}

// dispatchPathTriggers invokes trigger scripts for registrations with at
// least one matching path trigger.
func dispatchPathTriggers(cfg *config.Config, regs []packagedTrigger, touchedPaths []string) {
	for _, reg := range regs {
		names := matchedPathTriggers(reg.triggers, touchedPaths)
		if len(names) == 0 {
			continue
		}
		if err := runHookScript(cfg, reg.pkgName+":"+reg.pkgArch, flp.V1TriggerHookName, reg.script, names...); err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
		}
	}
}

// RunNamedTriggers implements the trigger-run command. Every installed package
// that declared one of the requested trigger names has its trigger script run
// with the matching names as arguments.
func RunNamedTriggers(cfg *config.Config, database *db.DB, names []string) error {
	requested := flp.NormalizeTriggers(names)
	if len(requested) == 0 {
		return fmt.Errorf("no trigger name specified")
	}
	e := NewEngine(cfg, database)
	regs, err := e.installedPackagedTriggers()
	if err != nil {
		return err
	}
	ran := 0
	var firstErr error
	for _, reg := range regs {
		matched := matchedRequestedTriggers(reg.triggers, requested)
		if len(matched) == 0 {
			continue
		}
		ran++
		if err := runHookScript(e.Cfg, reg.pkgName+":"+reg.pkgArch, flp.V1TriggerHookName, reg.script, matched...); err != nil {
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	if ran == 0 {
		return fmt.Errorf("no installed package registers trigger %s", strings.Join(requested, ", "))
	}
	return firstErr
}
