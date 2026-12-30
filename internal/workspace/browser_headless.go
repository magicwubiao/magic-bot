package workspace

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// browserCandidates returns plausible Chromium-family executable paths.
func browserCandidates(override string) []string {
	var out []string
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	add(override)
	add(os.Getenv("MAGICBOT_BROWSER"))
	names := []string{"chromium", "chromium-browser", "google-chrome", "google-chrome-stable", "microsoft-edge", "msedge", "chrome"}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			add(p)
		}
	}
	if runtime.GOOS == "windows" {
		for _, base := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")} {
			if base == "" {
				continue
			}
			add(filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"))
			add(filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"))
		}
	}
	if runtime.GOOS == "darwin" {
		add("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
		add("/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge")
		add("/Applications/Chromium.app/Contents/MacOS/Chromium")
	}
	return out
}

// findBrowser returns the first available headless-browser executable.
func findBrowser(override string) string {
	for _, p := range browserCandidates(override) {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
		if p, err := exec.LookPath(p); err == nil {
			return p
		}
	}
	return ""
}

// renderHeadless loads pageURL in a headless Chromium-based browser and
// returns the rendered DOM after JavaScript execution. The browser profile is
// persisted under <workspace>/.browser/chrome-profile so logins/cookies carry
// over between calls.
func (w *Workspace) renderHeadless(ctx context.Context, pageURL string) (string, error) {
	bin := findBrowser(w.browserPath)
	if bin == "" {
		return "", fmt.Errorf("no headless browser found (install Chrome/Edge/Chromium or set MAGICBOT_BROWSER)")
	}
	profile := filepath.Join(w.Root, ".browser", "chrome-profile")
	if err := os.MkdirAll(profile, 0o755); err != nil {
		return "", err
	}
	runCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	args := []string{
		"--headless=new",
		"--disable-gpu",
		"--disable-dev-shm-usage",
		"--no-first-run",
		"--no-default-browser-check",
		"--hide-scrollbars",
		"--user-data-dir=" + profile,
		"--virtual-time-budget=8000",
		"--timeout=20000",
		"--dump-dom",
		pageURL,
	}
	cmd := exec.CommandContext(runCtx, bin, args...)
	var stdout, stderr limitedBuffer
	stdout.limit = 2 << 20
	stderr.limit = 16 << 10
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// Fall back to the legacy headless flag for older Chromium versions.
		if !errors.Is(runCtx.Err(), context.DeadlineExceeded) && strings.Contains(strings.ToLower(stderr.String()), "headless") {
			args[0] = "--headless"
			cmd2 := exec.CommandContext(runCtx, bin, args...)
			var out2 limitedBuffer
			out2.limit = 2 << 20
			cmd2.Stdout = &out2
			cmd2.Stderr = io.Discard
			if err2 := cmd2.Run(); err2 == nil && strings.TrimSpace(out2.String()) != "" {
				return out2.String(), nil
			}
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("headless render failed: %s", truncateStr(msg, 400))
	}
	dom := stdout.String()
	if strings.TrimSpace(dom) == "" {
		return "", fmt.Errorf("headless render returned empty DOM")
	}
	return dom, nil
}

func truncateStr(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "..."
}

// hasRenderableScripts reports whether an HTML page likely needs JavaScript
// to render its main content.
func hasRenderableScripts(html string) bool {
	lower := strings.ToLower(html)
	if !strings.Contains(lower, "<script") {
		return false
	}
	// Heuristic: empty root mounts or inline script apps.
	for _, marker := range []string{`id="root"`, `id="app"`, `id='root'`, `id='app'`, "window.__", "react", "vue", "angular"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}
