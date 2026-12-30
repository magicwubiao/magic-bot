package workspace

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
)

var (
	sandboxProbeMu    sync.Mutex
	sandboxProbeCache = map[string]bool{}
)

func probeSandbox(kind, bin string) bool {
	sandboxProbeMu.Lock()
	if ok, seen := sandboxProbeCache[kind]; seen {
		sandboxProbeMu.Unlock()
		return ok
	}
	sandboxProbeMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	var cmd *exec.Cmd
	switch kind {
	case "bwrap":
		cmd = exec.CommandContext(ctx, bin, "--ro-bind", "/", "/", "--dev", "/dev", "--proc", "/proc", "--", "/bin/true")
	case "firejail":
		cmd = exec.CommandContext(ctx, bin, "--quiet", "--noprofile", "/bin/true")
	default:
		return false
	}
	ok := cmd.Run() == nil
	sandboxProbeMu.Lock()
	sandboxProbeCache[kind] = ok
	sandboxProbeMu.Unlock()
	return ok
}

// resolveSandbox returns the sandbox implementation to use ("bwrap",
// "firejail" or "" for none) based on the configured mode.
func resolveSandbox(mode string) string {
	if runtime.GOOS == "windows" {
		return ""
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "auto"
	}
	if mode == "none" || mode == "off" || mode == "disabled" {
		return ""
	}
	try := func(kind string) bool {
		if mode != "auto" && mode != kind {
			return false
		}
		bin, err := exec.LookPath(kind)
		if err != nil {
			return false
		}
		return probeSandbox(kind, bin)
	}
	if try("bwrap") {
		return "bwrap"
	}
	if try("firejail") {
		return "firejail"
	}
	return ""
}

// wrapSandboxCommand rewrites cmd/args to run inside the selected sandbox.
// It returns the sandbox kind actually applied ("" when running unsandboxed).
func wrapSandboxCommand(mode, root, dir, cmdline string) (name string, args []string, kind string) {
	kind = resolveSandbox(mode)
	switch kind {
	case "bwrap":
		bin, err := exec.LookPath("bwrap")
		if err != nil {
			return "", nil, ""
		}
		return bin, bwrapArgs(root, dir, cmdline), "bwrap"
	case "firejail":
		bin, err := exec.LookPath("firejail")
		if err != nil {
			return "", nil, ""
		}
		args = []string{
			"--quiet", "--noprofile",
			"--private=" + root,
			"--", "/bin/sh", "-c", cmdline,
		}
		return bin, args, "firejail"
	}
	return "", nil, ""
}

// bwrapArgs builds bubblewrap arguments. Mounts are applied in order: an
// isolated /tmp is mounted first, then the workspace root is bind-mounted at
// its original path so workspaces under /tmp (e.g. t.TempDir() or systemd
// PrivateTmp) remain visible before --chdir.
func bwrapArgs(root, dir, cmdline string) []string {
	return []string{
		"--die-with-parent", "--new-session",
		"--ro-bind", "/", "/",
		"--tmpfs", "/tmp",
		"--bind", root, root,
		"--dev", "/dev",
		"--proc", "/proc",
		"--chdir", dir,
		"--setenv", "HOME", root,
		"--", "/bin/sh", "-c", cmdline,
	}
}

// SandboxKind reports which OS sandbox would be used for this workspace.
func (w *Workspace) SandboxKind() string {
	return resolveSandbox(w.sandboxMode)
}
