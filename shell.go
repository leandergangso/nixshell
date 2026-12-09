package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

const (
	internalCmd    = "__nixshell_enter"
	envBasePath    = "NIXSHELL_BASE_PATH"
	envDevPath     = "NIXSHELL_PATH"
	envKeepFile    = "NIXSHELL_KEEP_ENV_FILE"
	envRealZdotdir = "NIXSHELL_REAL_ZDOTDIR"
	envBaseEnvFile = "NIXSHELL_BASE_ENV_FILE"
)

func shellCommand(args []string) error {
	if len(args) > 0 && args[0] == internalCmd {
		return runInternal(args[1:])
	}

	devShell := "."
	nixArgs := []string{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			nixArgs = append(nixArgs, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") {
			if a == "-c" || a == "--command" {
				return fmt.Errorf("nixshell runs your shell; do not pass %s (use nix develop directly for command mode)", a)
			}
			// Pass through nix develop flags. Use `--` for ambiguous cases.
			nixArgs = append(nixArgs, a)
			if strings.Contains(a, "=") {
				continue
			}
			n := nixFlagValueCount(a)
			for j := 0; j < n && i+1 < len(args); j++ {
				i++
				nixArgs = append(nixArgs, args[i])
			}
			continue
		}
		if devShell != "." {
			return fmt.Errorf("expected at most one devShell")
		}
		devShell = normalizeDevShell(a)
	}

	nix, err := exec.LookPath("nix")
	if err != nil {
		return err
	}

	shell, err := currentShell()
	if err != nil {
		return err
	}
	name := shellName(shell)

	self, err := selfExe()
	if err != nil {
		return err
	}

	baseEnvFile, err := writeBaseEnvFile()
	if err != nil {
		// best-effort: without a base env snapshot we can't re-apply nix env after rc,
		// but PATH handling will still work.
		fmt.Fprintln(os.Stderr, "nixshell: warning: could not snapshot env:", err)
		baseEnvFile = ""
	}

	nixArgv := []string{
		"nix",
		"--extra-experimental-features", "nix-command flakes",
		"develop", devShell,
	}
	nixArgv = append(nixArgv, nixArgs...)
	nixArgv = append(nixArgv,
		"--command", self, internalCmd,
		"--shell", shell,
		"--name", name,
		"--base-path", os.Getenv("PATH"),
	)
	if baseEnvFile != "" {
		nixArgv = append(nixArgv, "--base-env-file", baseEnvFile)
	}
	if zd := os.Getenv("ZDOTDIR"); zd != "" {
		nixArgv = append(nixArgv, "--real-zdotdir", zd)
	}

	env := os.Environ()
	env = setEnv(env, "SHELL", shell)

	if err := syscall.Exec(nix, nixArgv, env); err != nil {
		if baseEnvFile != "" {
			_ = os.Remove(baseEnvFile)
		}
		return err
	}
	return nil
}

func runInternal(args []string) error {
	shell := ""
	name := ""
	baseEnvFile := ""
	basePathArg := ""
	hasBasePathArg := false
	realZdotdirArg := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--shell":
			i++
			if i >= len(args) {
				return fmt.Errorf("missing value for --shell")
			}
			shell = args[i]
		case "--name":
			i++
			if i >= len(args) {
				return fmt.Errorf("missing value for --name")
			}
			name = args[i]
		case "--base-env-file":
			i++
			if i >= len(args) {
				return fmt.Errorf("missing value for --base-env-file")
			}
			baseEnvFile = args[i]
		case "--base-path":
			i++
			if i >= len(args) {
				return fmt.Errorf("missing value for --base-path")
			}
			basePathArg = args[i]
			hasBasePathArg = true
		case "--real-zdotdir":
			i++
			if i >= len(args) {
				return fmt.Errorf("missing value for --real-zdotdir")
			}
			realZdotdirArg = args[i]
		default:
			return fmt.Errorf("unknown internal arg: %s", args[i])
		}
	}
	if shell == "" {
		shell = os.Getenv("SHELL")
	}
	if name == "" {
		name = shellName(shell)
	}
	if shell == "" {
		return fmt.Errorf("no shell specified")
	}

	basePath := basePathArg
	hasBasePath := hasBasePathArg
	if !hasBasePath {
		basePath, hasBasePath = os.LookupEnv(envBasePath)
	}
	currentPath := os.Getenv("PATH")
	devPath := ""
	if hasBasePath && basePath != "" {
		devPath = diffPath(currentPath, basePath)
	}

	// Compute env vars set/changed by nix develop (compared to base env) so we
	// can re-apply them after the user's rc runs. This ensures nix-provided
	// variables (and tool-specific vars like CC, PKG_CONFIG_PATH, etc.) win
	// over rc defaults, matching nix develop's effective priority.
	changed := map[string]string{}
	removed := []string{}
	if baseEnvFile != "" {
		baseEnv, err := readEnvFile(baseEnvFile)
		_ = os.Remove(baseEnvFile)
		if err == nil {
			changed, removed = diffEnv(os.Environ(), baseEnv)
			filterChanged(changed)
			removed = filterRemoved(removed)
		} else {
			fmt.Fprintln(os.Stderr, "nixshell: warning: could not read base env snapshot:", err)
		}
	}

	// Restore caller PATH so user's rc sees their normal PATH.
	if hasBasePath {
		if basePath != "" {
			_ = os.Setenv("PATH", basePath)
		}
		// if basePath was empty, don't clobber PATH
		_ = os.Unsetenv(envBasePath)
	} else {
		_ = os.Unsetenv(envBasePath)
	}
	_ = os.Unsetenv(envRealZdotdir)

	if devPath != "" {
		_ = os.Setenv(envDevPath, devPath)
	} else {
		_ = os.Unsetenv(envDevPath)
	}

	keepFile := ""
	if supportsHook(name) {
		if len(changed) > 0 || len(removed) > 0 {
			f, err := writeKeepEnvFile(name, changed, removed)
			if err == nil {
				keepFile = f
			} else {
				fmt.Fprintln(os.Stderr, "nixshell: warning: could not persist nix env overrides:", err)
				// Degraded fallback: apply now (rc may override some vars).
				for k, v := range changed {
					_ = os.Setenv(k, v)
				}
				for _, k := range removed {
					_ = os.Unsetenv(k)
				}
			}
		}
		if keepFile != "" {
			_ = os.Setenv(envKeepFile, keepFile)
		} else {
			_ = os.Unsetenv(envKeepFile)
		}
	} else {
		// No rc hook: apply nix-changed env now (rc may still override for generic shells).
		for k, v := range changed {
			_ = os.Setenv(k, v)
		}
		for _, k := range removed {
			_ = os.Unsetenv(k)
		}
		_ = os.Unsetenv(envKeepFile)
	}

	// Ensure SHELL points to the user's shell (nix develop may set it to bash).
	_ = os.Setenv("SHELL", shell)

	// For zsh, make sure REAL_ZDOTDIR is set to a sane default.
	if name == "zsh" {
		real := realZdotdirArg
		if real == "" {
			real = os.Getenv("ZDOTDIR")
		}
		if real == "" {
			real = os.Getenv("HOME")
		}
		_ = os.Setenv(envRealZdotdir, real)
	} else {
		_ = os.Unsetenv(envRealZdotdir)
	}

	argv, extraEnv, cleanup, err := shellLaunch(name, shell)
	if err != nil {
		return err
	}
	_ = cleanup // process will be replaced; temp shim files are in cache

	env := os.Environ()
	for k, v := range extraEnv {
		env = setEnv(env, k, v)
	}

	return syscall.Exec(shell, argv, env)
}

func shellLaunch(name, shell string) (argv []string, extraEnv map[string]string, cleanup func(), err error) {
	extraEnv = map[string]string{}
	cleanup = func() {}
	switch name {
	case "bash":
		shim, err := bashShim()
		if err != nil {
			return nil, nil, nil, err
		}
		return []string{shell, "--noprofile", "--rcfile", shim, "-i"}, extraEnv, cleanup, nil
	case "zsh":
		dir, err := zshShim()
		if err != nil {
			return nil, nil, nil, err
		}
		extraEnv["ZDOTDIR"] = dir
		return []string{shell, "-i"}, extraEnv, cleanup, nil
	case "fish":
		shim, err := fishShim()
		if err != nil {
			return nil, nil, nil, err
		}
		return []string{shell, "-i", "--init-command", shim}, extraEnv, cleanup, nil
	default:
		// Generic: run the user's shell interactively. We cannot reliably hook
		// rc files for unknown shells, but the nix dev environment (env vars +
		// PATH delta prepended) is applied so tools are available.
		if dev := os.Getenv(envDevPath); dev != "" {
			_ = os.Setenv("PATH", dev+string(os.PathListSeparator)+os.Getenv("PATH"))
			_ = os.Unsetenv(envDevPath)
		}
		fmt.Fprintln(os.Stderr, "nixshell: using basic mode for", name, "(rc-hook not supported; nix env/PATH applied)")
		return []string{shell, "-i"}, extraEnv, cleanup, nil
	}
}

func currentShell() (string, error) {
	// Prefer the user's configured default shell.
	if shell := os.Getenv("SHELL"); shell != "" {
		if resolved, err := exec.LookPath(shell); err == nil {
			return resolved, nil
		}
		// If SHELL is an absolute path, accept it if it exists.
		if filepath.IsAbs(shell) {
			if _, err := os.Stat(shell); err == nil {
				return shell, nil
			}
		}
	}

	// Fallback: parent process executable (Linux).
	if target, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", os.Getppid())); err == nil && target != "" {
		target = strings.TrimSuffix(target, " (deleted)")
		if target != "" {
			if _, err := os.Stat(target); err == nil {
				return target, nil
			}
		}
	}

	return "", fmt.Errorf("could not determine shell (SHELL=%q)", os.Getenv("SHELL"))
}

func shellName(shell string) string {
	base := filepath.Base(shell)
	// login shells sometimes appear as -bash
	base = strings.TrimPrefix(base, "-")
	return base
}

func supportsHook(name string) bool {
	switch name {
	case "bash", "zsh", "fish":
		return true
	default:
		return false
	}
}

func filterChanged(changed map[string]string) {
	// Never re-apply PATH via keep file; PATH is handled by devPath.
	delete(changed, "PATH")
	delete(changed, envBasePath)
	delete(changed, envBaseEnvFile)
	delete(changed, envRealZdotdir)
	delete(changed, envDevPath)
	delete(changed, envKeepFile)
	delete(changed, "SHELL")
	// Volatile/shell-session vars should not be forced.
	for _, k := range []string{"PWD", "OLDPWD", "SHLVL", "_", "RANDOM", "SECONDS", "HISTCMD", "PIPESTATUS"} {
		delete(changed, k)
	}
	// Keep user prompt/customization vars owned by rc.
	for _, k := range []string{"PS1", "PS2", "PROMPT", "PROMPT_COMMAND", "RPROMPT", "RPS1", "RPS2", "HOME", "USER", "LOGNAME"} {
		delete(changed, k)
	}
	// ZDOTDIR is managed by the zsh shim.
	delete(changed, "ZDOTDIR")
}

func filterRemoved(removed []string) []string {
	out := make([]string, 0, len(removed))
	for _, k := range removed {
		switch k {
		case "PATH", envBasePath, envBaseEnvFile, envRealZdotdir, envDevPath, envKeepFile, "SHELL", "ZDOTDIR",
			"PWD", "OLDPWD", "SHLVL", "_", "RANDOM", "SECONDS", "HISTCMD", "PIPESTATUS",
			"PS1", "PS2", "PROMPT", "PROMPT_COMMAND", "RPROMPT", "RPS1", "RPS2", "HOME", "USER", "LOGNAME":
			continue
		}
		out = append(out, k)
	}
	return out
}

func selfExe() (string, error) {
	if exe, err := os.Readlink("/proc/self/exe"); err == nil && exe != "" {
		exe = strings.TrimSuffix(exe, " (deleted)")
		if _, err := os.Stat(exe); err == nil {
			return exe, nil
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("cannot locate nixshell binary for handoff: %w", err)
	}
	if _, err := os.Stat(exe); err != nil {
		return "", fmt.Errorf("cannot locate nixshell binary for handoff: %w", err)
	}
	return exe, nil
}

func normalizeDevShell(arg string) string {
	if arg == "" || arg == "." {
		return "."
	}
	if strings.ContainsAny(arg, "#/") {
		return arg
	}
	return ".#" + arg
}

func diffPath(current, base string) string {
	if current == "" {
		return ""
	}
	baseSet := map[string]bool{}
	for _, p := range splitPath(base) {
		baseSet[p] = true
	}
	seen := map[string]bool{}
	var dev []string
	for _, p := range splitPath(current) {
		if p == "" || baseSet[p] || seen[p] {
			continue
		}
		seen[p] = true
		dev = append(dev, p)
	}
	return strings.Join(dev, string(os.PathListSeparator))
}

func splitPath(p string) []string {
	if p == "" {
		return nil
	}
	return strings.Split(p, string(os.PathListSeparator))
}

func nixFlagValueCount(flag string) int {
	switch flag {
	case "--option":
		return 2
	case "--override-input", "--update-input", "-f", "--file", "--expr", "--profile", "--redirect", "--out-link", "-o",
		"--eval-store", "--include", "-I", "--inputs-from", "--override-flake", "--reference-lock-file",
		"--arg", "--argstr", "--keep", "-k", "--unset", "-u", "--phase", "--check", "--command-name":
		return 1
	default:
		return 0
	}
}

func setEnv(env []string, key, value string) []string {
	prefix := key + "="
	for i, e := range env {
		if strings.HasPrefix(e, prefix) {
			env[i] = prefix + value
			return env
		}
	}
	return append(env, prefix+value)
}

func writeBaseEnvFile() (string, error) {
	f, err := os.CreateTemp("", "nixshell-env-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	// NUL-delimited entries: KEY=VALUE\0
	for _, e := range os.Environ() {
		if _, err := f.WriteString(e); err != nil {
			f.Close()
			os.Remove(path)
			return "", err
		}
		if _, err := f.Write([]byte{0}); err != nil {
			f.Close()
			os.Remove(path)
			return "", err
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

func readEnvFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, part := range bytes.Split(data, []byte{0}) {
		if len(part) == 0 {
			continue
		}
		s := string(part)
		k, v, ok := strings.Cut(s, "=")
		if !ok {
			continue
		}
		out[k] = v
	}
	return out, nil
}

func diffEnv(current []string, base map[string]string) (changed map[string]string, removed []string) {
	changed = map[string]string{}
	curKeys := map[string]bool{}
	for _, e := range current {
		k, v, ok := strings.Cut(e, "=")
		if !ok {
			continue
		}
		curKeys[k] = true
		if bv, exists := base[k]; !exists || bv != v {
			changed[k] = v
		}
	}
	for k := range base {
		if !curKeys[k] {
			removed = append(removed, k)
		}
	}
	sort.Strings(removed)
	return changed, removed
}

func writeKeepEnvFile(shellName string, vars map[string]string, removed []string) (string, error) {
	f, err := os.CreateTemp("", "nixshell-keep-*")
	if err != nil {
		return "", err
	}
	path := f.Name()
	var b strings.Builder
	// Sort for determinism.
	keys := make([]string, 0, len(vars))
	for k := range vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	switch shellName {
	case "fish":
		for _, k := range keys {
			if !isValidEnvName(k) {
				continue
			}
			b.WriteString("set -gx ")
			b.WriteString(k)
			b.WriteString(" ")
			b.WriteString(fishQuote(vars[k]))
			b.WriteString("\n")
		}
		for _, k := range removed {
			if !isValidEnvName(k) {
				continue
			}
			b.WriteString("set -e ")
			b.WriteString(k)
			b.WriteString("\n")
		}
		b.WriteString("set -e NIXSHELL_KEEP_ENV_FILE\n")
	default:
		// bash/zsh compatible
		for _, k := range keys {
			if !isValidEnvName(k) {
				continue
			}
			b.WriteString("export ")
			b.WriteString(k)
			b.WriteString("=")
			b.WriteString(shQuote(vars[k]))
			b.WriteString("\n")
		}
		for _, k := range removed {
			if !isValidEnvName(k) {
				continue
			}
			b.WriteString("unset -v ")
			b.WriteString(k)
			b.WriteString("\n")
		}
		b.WriteString("unset NIXSHELL_KEEP_ENV_FILE\n")
	}

	if _, err := f.WriteString(b.String()); err != nil {
		f.Close()
		os.Remove(path)
		return "", err
	}
	if err := f.Close(); err != nil {
		os.Remove(path)
		return "", err
	}
	return path, nil
}

func isValidEnvName(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
			continue
		}
		if i > 0 && r >= '0' && r <= '9' {
			continue
		}
		return false
	}
	return true
}

func shQuote(s string) string {
	// single-quote, escape single quotes safely
	if s == "" {
		return "''"
	}
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

func fishQuote(s string) string {
	// Fish single quotes: only \\ and \' are recognized as escapes.
	if s == "" {
		return "''"
	}
	s = strings.ReplaceAll(s, "\\", "\\\\")
	s = strings.ReplaceAll(s, "'", "\\'")
	return "'" + s + "'"
}
