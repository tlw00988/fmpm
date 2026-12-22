package tx

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/flmpst/fmpm/internal/config"
	"github.com/flmpst/fmpm/internal/flp"
)

// runHookScript executes a v1 lifecycle hook. Hooks are intentionally not run
// against an alternate --root: without a chroot they would operate on the host.
func runHookScript(cfg *config.Config, pkg, hook, script string, args ...string) error {
	if cfg.IsCustomRoot() {
		return nil
	}
	if strings.TrimSpace(script) == "" {
		return nil
	}
	tmp, err := os.CreateTemp("", "fmpm-hook-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.WriteString(script); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0755); err != nil {
		return err
	}

	env := make([]string, 0, len(os.Environ()))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "LD_LIBRARY_PATH=") {
			continue
		}
		env = append(env, kv)
	}
	run := func(name string, args ...string) error {
		cmd := exec.Command(name, args...)
		cmd.Dir = "/"
		cmd.Env = env
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}

	err = run(tmpName, args...)
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return fmt.Errorf("hook %s for %s exited with status %d", hook, pkg, exitErr.ExitCode())
	}
	// No usable shebang/executable format: fall back to /bin/sh, matching v1.
	shArgs := append([]string{tmpName}, args...)
	if shErr := run("/bin/sh", shArgs...); shErr != nil {
		var shExit *exec.ExitError
		if errors.As(shErr, &shExit) {
			return fmt.Errorf("hook %s for %s exited with status %d", hook, pkg, shExit.ExitCode())
		}
		return fmt.Errorf("run hook %s for %s: %w", hook, pkg, shErr)
	}
	return nil
}

// runInstallPreHooks runs pre_install or pre_upgrade for each package. A
// non-zero exit aborts the transaction before any file is touched.
func (e *Engine) runInstallPreHooks(infos []*flp.PackageInfo) error {
	if e.Cfg.IsCustomRoot() {
		return nil
	}
	for _, info := range infos {
		oldPkg, err := e.DB.GetPackage(info.Meta.Name, info.Meta.Arch)
		if err != nil {
			return err
		}
		hook := "pre_install"
		if oldPkg != nil && oldPkg.Status == "installed" {
			hook = "pre_upgrade"
		}
		script := info.Hooks[hook]
		if strings.TrimSpace(script) == "" {
			continue
		}
		if err := runHookScript(e.Cfg, info.Meta.Name+":"+info.Meta.Arch, hook, script); err != nil {
			return fmt.Errorf("%s failed, aborting transaction: %w", hook, err)
		}
	}
	return nil
}
