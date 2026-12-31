// Package workspace provides a persistent per-bot directory with file tools,
// a bounded shell runner and a cookie-persistent browser-open tool.
package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/magicwubiao/magic-bot/internal/tool"
)

const (
	maxReadBytes   = 512 << 10
	maxWriteBytes  = 2 << 20
	maxOutputBytes = 64 << 10
	maxListEntries = 500
)

// Workspace is a rooted persistent directory for one bot.
type Workspace struct {
	Root      string
	AllowExec bool
	Logger    *slog.Logger
	client    *http.Client
	jar       *cookiejar.Jar

	sandboxMode  string // "", "auto", "none", "bwrap", "firejail"
	browserPath  string // optional headless browser executable override
	allowPrivate bool   // allow browser_open to reach private/loopback hosts
}

// SetSandboxMode configures the shell sandbox preference (see sandbox.go).
func (w *Workspace) SetSandboxMode(mode string) { w.sandboxMode = mode }

// SetBrowserPath overrides the headless browser executable used for rendering.
func (w *Workspace) SetBrowserPath(path string) { w.browserPath = path }

// SetAllowPrivateHosts allows browser_open to reach private/loopback hosts,
// mirroring bots.<name>.allow_private_hosts for the web tools. Call it once at
// startup, before the workspace is used.
func (w *Workspace) SetAllowPrivateHosts(allow bool) {
	if w.allowPrivate == allow {
		return
	}
	w.allowPrivate = allow
	c := tool.NewSafeHTTPClient(25*time.Second, allow)
	c.Jar = w.jar
	w.client = c
}

// New creates the workspace directory and a browser client with a persistent
// cookie jar stored under the workspace.
func New(root string, allowExec bool, logger *slog.Logger) (*Workspace, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("workspace: root is required")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	jar, _ := cookiejar.New(nil)
	w := &Workspace{Root: abs, AllowExec: allowExec, Logger: logger, jar: jar}
	w.client = tool.NewSafeHTTPClient(25*time.Second, false)
	w.client.Jar = jar
	w.loadCookies()
	return w, nil
}

func (w *Workspace) cookiesPath() string { return filepath.Join(w.Root, ".browser", "cookies.json") }

func (w *Workspace) saveCookies() {
	if w.jar == nil {
		return
	}
	hosts := w.readVisited()
	out := []*http.Cookie{}
	for _, h := range hosts {
		hu, err := url.Parse("https://" + h + "/")
		if err != nil {
			continue
		}
		out = append(out, w.jar.Cookies(hu)...)
	}
	payload := struct {
		Hosts   []string       `json:"hosts"`
		Cookies []*http.Cookie `json:"cookies"`
	}{hosts, out}
	data, err := json.Marshal(payload)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(w.cookiesPath()), 0o755); err != nil {
		return
	}
	_ = os.WriteFile(w.cookiesPath(), data, 0o600)
}

func (w *Workspace) readVisited() []string {
	data, err := os.ReadFile(w.cookiesPath())
	if err != nil {
		return nil
	}
	var payload struct {
		Hosts []string `json:"hosts"`
	}
	_ = json.Unmarshal(data, &payload)
	return payload.Hosts
}

func (w *Workspace) loadCookies() {
	data, err := os.ReadFile(w.cookiesPath())
	if err != nil {
		return
	}
	var payload struct {
		Hosts   []string       `json:"hosts"`
		Cookies []*http.Cookie `json:"cookies"`
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	byHost := map[string][]*http.Cookie{}
	for _, c := range payload.Cookies {
		if c == nil {
			continue
		}
		h := c.Domain
		if h == "" {
			h = "example.com"
		}
		byHost[h] = append(byHost[h], c)
	}
	for h, cs := range byHost {
		for _, scheme := range []string{"https", "http"} {
			if u, err := url.Parse(scheme + "://" + strings.TrimPrefix(h, ".") + "/"); err == nil {
				w.jar.SetCookies(u, cs)
			}
		}
	}
}

func (w *Workspace) noteHost(host string) {
	hosts := w.readVisited()
	for _, h := range hosts {
		if h == host {
			return
		}
	}
	hosts = append(hosts, host)
	data, _ := json.Marshal(map[string]any{"hosts": hosts})
	if data != nil {
		_ = os.MkdirAll(filepath.Dir(w.cookiesPath()), 0o755)
		_ = os.WriteFile(w.cookiesPath(), data, 0o600)
	}
}

// hasWindowsVolumePrefix reports whether p starts with a Windows drive
// designator such as "C:" or "C:/", independent of the host OS.
func hasWindowsVolumePrefix(p string) bool {
	if len(p) < 2 || p[1] != ':' {
		return false
	}
	c := p[0]
	return ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z')
}

// Resolve maps a user supplied relative path inside the workspace and rejects
// traversal or absolute paths escaping the root.
func (w *Workspace) Resolve(rel string) (string, error) {
	rel = strings.TrimSpace(rel)
	rel = strings.ReplaceAll(rel, "\\", "/")
	if rel == "" || rel == "." || rel == "/" {
		return w.Root, nil
	}
	// Reject absolute paths the same way on every host OS: Windows drive
	// letters ("C:/...", "C:...") and UNC prefixes ("//server/share") must
	// not slip through as workspace-relative paths on Linux/macOS.
	if hasWindowsVolumePrefix(rel) || strings.HasPrefix(rel, "//") {
		return "", fmt.Errorf("path escapes workspace: %q", rel)
	}
	clean := filepath.Clean(filepath.FromSlash(strings.TrimLeft(rel, "/")))
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes workspace: %q", rel)
	}
	full := filepath.Join(w.Root, clean)
	absRoot, err := filepath.Abs(w.Root)
	if err != nil {
		return "", err
	}
	absFull, err := filepath.Abs(full)
	if err != nil {
		return "", err
	}
	if absFull != absRoot && !strings.HasPrefix(absFull, absRoot+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes workspace: %q", rel)
	}
	// Resolve symlinks of the deepest existing ancestor to block symlink escapes.
	if realRoot, err := filepath.EvalSymlinks(absRoot); err == nil {
		if realFull, err := filepath.EvalSymlinks(absFull); err == nil {
			if realFull != realRoot && !strings.HasPrefix(realFull, realRoot+string(filepath.Separator)) {
				return "", fmt.Errorf("path escapes workspace via symlink: %q", rel)
			}
		}
	}
	return absFull, nil
}

// Tools returns the workspace tool set bound to w.
func (w *Workspace) Tools() []tool.Tool {
	list := tool.NewFuncTool("workspace_list", "列出工作区目录中的文件与子目录（path 相对于工作区根目录，默认 .）。",
		json.RawMessage(`{"type":"object","properties":{"path":{"type":"string","description":"目录路径，默认 ."}}}`),
		func(_ context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Path string `json:"path"`
			}
			if err := decode(args, &in); err != nil {
				return "", err
			}
			full, err := w.Resolve(in.Path)
			if err != nil {
				return "", err
			}
			entries, err := os.ReadDir(full)
			if err != nil {
				return "", err
			}
			var b strings.Builder
			for i, e := range entries {
				if i >= maxListEntries {
					fmt.Fprintf(&b, "... (truncated at %d entries)\n", maxListEntries)
					break
				}
				info, _ := e.Info()
				if e.IsDir() {
					fmt.Fprintf(&b, "%s/\n", e.Name())
				} else if info != nil {
					fmt.Fprintf(&b, "%s  (%d bytes)\n", e.Name(), info.Size())
				} else {
					fmt.Fprintf(&b, "%s\n", e.Name())
				}
			}
			if b.Len() == 0 {
				return "(empty directory)", nil
			}
			return b.String(), nil
		})

	read := tool.NewFuncTool("workspace_read", "读取工作区中的文本文件。支持 txt/md/csv/json/html/code；Office/PDF 请用 read_document。",
		json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"max_chars":{"type":"integer"}},"required":["path"]}`),
		func(_ context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Path     string `json:"path"`
				MaxChars int    `json:"max_chars"`
			}
			if err := decode(args, &in); err != nil {
				return "", err
			}
			full, err := w.Resolve(in.Path)
			if err != nil {
				return "", err
			}
			f, err := os.Open(full)
			if err != nil {
				return "", err
			}
			defer f.Close()
			data, err := io.ReadAll(io.LimitReader(f, maxReadBytes+1))
			if err != nil {
				return "", err
			}
			if len(data) > maxReadBytes {
				return "", fmt.Errorf("file exceeds %d bytes", maxReadBytes)
			}
			out := string(data)
			limit := in.MaxChars
			if limit <= 0 || limit > 20000 {
				limit = 20000
			}
			if r := []rune(out); len(r) > limit {
				out = string(r[:limit]) + "\n...(truncated)"
			}
			if strings.TrimSpace(out) == "" {
				return "(empty file)", nil
			}
			return out, nil
		})

	write := tool.NewFuncTool("workspace_write", "在工作区写入（或追加）文本文件；中间目录会自动创建。用于保存笔记、草稿、代码、数据文件。",
		json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"},"append":{"type":"boolean"}},"required":["path","content"]}`),
		func(_ context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Path    string `json:"path"`
				Content string `json:"content"`
				Append  bool   `json:"append"`
			}
			if err := decode(args, &in); err != nil {
				return "", err
			}
			if len(in.Content) > maxWriteBytes {
				return "", fmt.Errorf("content exceeds %d bytes", maxWriteBytes)
			}
			full, err := w.Resolve(in.Path)
			if err != nil {
				return "", err
			}
			if full == w.Root {
				return "", fmt.Errorf("path must be a file")
			}
			if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
				return "", err
			}
			flags := os.O_CREATE | os.O_WRONLY
			if in.Append {
				flags |= os.O_APPEND
			} else {
				flags |= os.O_TRUNC
			}
			f, err := os.OpenFile(full, flags, 0o644)
			if err != nil {
				return "", err
			}
			if _, err := f.WriteString(in.Content); err != nil {
				f.Close()
				return "", err
			}
			if err := f.Close(); err != nil {
				return "", err
			}
			rel, _ := filepath.Rel(w.Root, full)
			return fmt.Sprintf("已写入 %s (%d bytes)", filepath.ToSlash(rel), len(in.Content)), nil
		})

	del := tool.NewFuncTool("workspace_delete", "删除工作区中的文件或目录（此操作不可恢复，高风险，可能触发人工审批）。",
		json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"recursive":{"type":"boolean"}},"required":["path"]}`),
		func(_ context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Path      string `json:"path"`
				Recursive bool   `json:"recursive"`
			}
			if err := decode(args, &in); err != nil {
				return "", err
			}
			if strings.TrimSpace(in.Path) == "" || strings.TrimSpace(in.Path) == "." {
				return "", fmt.Errorf("refusing to delete workspace root")
			}
			full, err := w.Resolve(in.Path)
			if err != nil {
				return "", err
			}
			if full == w.Root {
				return "", fmt.Errorf("refusing to delete workspace root")
			}
			info, err := os.Lstat(full)
			if err != nil {
				return "", err
			}
			if info.IsDir() && !in.Recursive {
				return "", fmt.Errorf("target is a directory; set recursive=true to delete it")
			}
			if err := os.RemoveAll(full); err != nil {
				return "", err
			}
			return "已删除 " + in.Path, nil
		})

	tools := []tool.Tool{list, read, write, del}
	if w.AllowExec {
		tools = append(tools, w.execTool())
	}
	tools = append(tools, w.browserTool())
	return tools
}

func decode(args json.RawMessage, v any) error {
	if len(args) == 0 || string(args) == "null" {
		args = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(args, v); err != nil {
		return fmt.Errorf("invalid arguments: %w", err)
	}
	return nil
}

func (w *Workspace) execTool() tool.Tool {
	return tool.NewFuncTool("shell_exec", "在工作区内执行 shell 命令（默认超时 30 秒，输出截断 64KB）。工作目录是机器人的持久工作区；用于运行脚本、处理文件、构建与测试。高风险命令可能触发人工审批。",
		json.RawMessage(`{"type":"object","properties":{"command":{"type":"string"},"timeout_seconds":{"type":"integer","description":"超时秒数，默认 30，最大 300"},"cwd":{"type":"string"}},"required":["command"]}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Command        string `json:"command"`
				TimeoutSeconds int    `json:"timeout_seconds"`
				Cwd            string `json:"cwd"`
			}
			if err := decode(args, &in); err != nil {
				return "", err
			}
			cmdline := strings.TrimSpace(in.Command)
			if cmdline == "" {
				return "", fmt.Errorf("command is required")
			}
			dir := w.Root
			if strings.TrimSpace(in.Cwd) != "" {
				d, err := w.Resolve(in.Cwd)
				if err != nil {
					return "", err
				}
				dir = d
			}
			timeout := time.Duration(in.TimeoutSeconds) * time.Second
			if timeout <= 0 {
				timeout = 30 * time.Second
			}
			if timeout > 300*time.Second {
				timeout = 300 * time.Second
			}
			runCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			var cmd *exec.Cmd
			if runtime.GOOS == "windows" {
				cmd = exec.CommandContext(runCtx, "cmd", "/C", cmdline)
			} else {
				bin, args, kind := wrapSandboxCommand(w.sandboxMode, w.Root, dir, cmdline)
				if kind != "" {
					cmd = exec.CommandContext(runCtx, bin, args...)
				} else {
					cmd = exec.CommandContext(runCtx, "/bin/sh", "-c", cmdline)
				}
			}
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "MAGICBOT_WORKSPACE="+w.Root, "HOME="+w.Root)
			var buf limitedBuffer
			buf.limit = maxOutputBytes
			cmd.Stdout = &buf
			cmd.Stderr = &buf
			err := cmd.Run()
			out := strings.TrimSpace(buf.String())
			if runCtx.Err() == context.DeadlineExceeded {
				return "", fmt.Errorf("command timed out after %s\n%s", timeout, out)
			}
			if err != nil {
				if out == "" {
					return "", fmt.Errorf("command failed: %w", err)
				}
				return fmt.Sprintf("exit error: %v\n%s", err, out), nil
			}
			if out == "" {
				return "(no output)", nil
			}
			return out, nil
		})
}

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len() < b.limit {
		rem := b.limit - b.Len()
		if len(p) > rem {
			b.Buffer.Write(p[:rem])
		} else {
			b.Buffer.Write(p)
		}
	}
	return len(p), nil
}

var (
	reTitle  = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)
	reScript = regexp.MustCompile(`(?is)<(script|style|noscript|svg)[^>]*>.*?</(script|style|noscript|svg)>`)
	reHref   = regexp.MustCompile(`(?is)<a\s+[^>]*href="([^"]+)"[^>]*>(.*?)</a>`)
	reTags   = regexp.MustCompile(`(?s)<[^>]*>`)
)

func (w *Workspace) browserTool() tool.Tool {
	return tool.NewFuncTool("browser_open", "用持久化浏览器会话打开一个网页：保存并复用 Cookie（登录态），返回标题、正文文本和页面链接。默认检测到前端渲染页面（含脚本的 SPA）时使用无头 Chrome/Edge 执行 JavaScript 后提取渲染后的 DOM（render=true 可强制渲染）。",
		json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"},"max_chars":{"type":"integer"},"render":{"type":"boolean","description":"强制使用无头浏览器执行 JavaScript 后返回渲染结果"}},"required":["url"]}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				URL      string `json:"url"`
				MaxChars int    `json:"max_chars"`
				Render   bool   `json:"render"`
			}
			if err := decode(args, &in); err != nil {
				return "", err
			}
			u, err := url.Parse(strings.TrimSpace(in.URL))
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return "", fmt.Errorf("invalid url (http/https required)")
			}
			if !w.allowPrivate {
				if err := tool.ValidateHost(ctx, u.Hostname()); err != nil {
					return "", err
				}
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
			if err != nil {
				return "", err
			}
			req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/124.0 Safari/537.36")
			req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json,text/plain,*/*")
			resp, err := w.client.Do(req)
			if err != nil {
				return "", err
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
			if err != nil {
				return "", err
			}
			w.noteHost(u.Host)
			w.saveCookies()
			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				return "", fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
			}
			raw := string(body)
			renderedNote := ""
			if in.Render || hasRenderableScripts(raw) {
				if dom, rerr := w.renderHeadless(ctx, u.String()); rerr == nil {
					raw = dom
					renderedNote = "Rendered: headless browser (JavaScript executed)\n"
				} else if in.Render {
					if w.Logger != nil {
						w.Logger.Warn("headless render failed, using static html", "url", u.String(), "err", rerr)
					}
					renderedNote = "Rendered: static HTML (headless browser unavailable)\n"
				}
			}
			limit := in.MaxChars
			if limit <= 0 || limit > 15000 {
				limit = 6000
			}
			title := ""
			if m := reTitle.FindStringSubmatch(raw); len(m) == 2 {
				title = strings.TrimSpace(reTags.ReplaceAllString(m[1], ""))
				title = htmlUnescape(title)
			}
			var links []string
			for _, m := range reHref.FindAllStringSubmatch(raw, 30) {
				href := strings.TrimSpace(m[1])
				if strings.HasPrefix(href, "http") || strings.HasPrefix(href, "/") {
					links = append(links, href)
				}
			}
			text := raw
			if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "html") || strings.Contains(strings.ToLower(raw), "<html") {
				text = reScript.ReplaceAllString(text, " ")
				text = reTags.ReplaceAllString(text, " ")
				text = strings.Join(strings.Fields(htmlUnescape(text)), " ")
			}
			r := []rune(strings.TrimSpace(text))
			if len(r) > limit {
				text = string(r[:limit]) + "...(truncated)"
			}
			var b strings.Builder
			if title != "" {
				fmt.Fprintf(&b, "Title: %s\n", title)
			}
			fmt.Fprintf(&b, "%sURL: %s\n\n%s", renderedNote, resp.Request.URL.String(), text)
			if len(links) > 0 {
				b.WriteString("\n\nLinks:\n")
				seen := map[string]bool{}
				n := 0
				for _, l := range links {
					if seen[l] {
						continue
					}
					seen[l] = true
					fmt.Fprintf(&b, "- %s\n", l)
					if n++; n >= 20 {
						break
					}
				}
			}
			return b.String(), nil
		})
}

func htmlUnescape(s string) string {
	r := strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'", "&nbsp;", " ")
	return r.Replace(s)
}

// Save writes raw bytes to rel inside the workspace, creating parent dirs.
func (w *Workspace) Save(rel string, data []byte) (string, error) {
	full, err := w.Resolve(rel)
	if err != nil {
		return "", err
	}
	if full == w.Root {
		return "", fmt.Errorf("path must be a file")
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return "", err
	}
	if err := os.WriteFile(full, data, 0o644); err != nil {
		return "", err
	}
	return full, nil
}

// ReadBytes reads up to limit bytes of rel from the workspace.
func (w *Workspace) ReadBytes(rel string, limit int64) ([]byte, error) {
	if limit <= 0 {
		limit = 20 << 20
	}
	full, err := w.Resolve(rel)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("file exceeds %d bytes", limit)
	}
	return data, nil
}

// FileEntry describes one entry returned by List.
type FileEntry struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"`
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"`
	Modified time.Time `json:"modified"`
}

// List returns the entries of a directory inside the workspace. Paths are
// relative to the workspace root with forward slashes.
func (w *Workspace) List(rel string) ([]FileEntry, error) {
	full, err := w.Resolve(rel)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("not a directory: %q", rel)
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		return nil, err
	}
	out := make([]FileEntry, 0, len(entries))
	for i, e := range entries {
		if i >= maxListEntries {
			break
		}
		ei, err := e.Info()
		if err != nil {
			continue
		}
		abs := filepath.Join(full, e.Name())
		r, err := filepath.Rel(w.Root, abs)
		if err != nil {
			continue
		}
		out = append(out, FileEntry{
			Name:     e.Name(),
			Path:     filepath.ToSlash(r),
			Dir:      e.IsDir(),
			Size:     ei.Size(),
			Modified: ei.ModTime(),
		})
	}
	return out, nil
}

// Mkdir creates a directory (including parents) inside the workspace.
func (w *Workspace) Mkdir(rel string) (string, error) {
	if strings.TrimSpace(rel) == "" || strings.TrimSpace(rel) == "." || strings.TrimSpace(rel) == "/" {
		return "", fmt.Errorf("path is required")
	}
	full, err := w.Resolve(rel)
	if err != nil {
		return "", err
	}
	if full == w.Root {
		return "", fmt.Errorf("path is required")
	}
	if err := os.MkdirAll(full, 0o755); err != nil {
		return "", err
	}
	return full, nil
}

// Rename moves or renames a file or directory inside the workspace.
func (w *Workspace) Rename(from, to string) error {
	if strings.TrimSpace(from) == "" || strings.TrimSpace(from) == "." || strings.TrimSpace(from) == "/" {
		return fmt.Errorf("source path is required")
	}
	if strings.TrimSpace(to) == "" || strings.TrimSpace(to) == "." || strings.TrimSpace(to) == "/" {
		return fmt.Errorf("target path is required")
	}
	src, err := w.Resolve(from)
	if err != nil {
		return err
	}
	dst, err := w.Resolve(to)
	if err != nil {
		return err
	}
	if src == w.Root || dst == w.Root {
		return fmt.Errorf("refusing to rename workspace root")
	}
	if _, err := os.Lstat(src); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	return os.Rename(src, dst)
}

// Delete removes a file or directory (with recursive) inside the workspace.
// The workspace root itself can never be removed.
func (w *Workspace) Delete(rel string, recursive bool) error {
	if strings.TrimSpace(rel) == "" || strings.TrimSpace(rel) == "." || strings.TrimSpace(rel) == "/" {
		return fmt.Errorf("refusing to delete workspace root")
	}
	full, err := w.Resolve(rel)
	if err != nil {
		return err
	}
	if full == w.Root {
		return fmt.Errorf("refusing to delete workspace root")
	}
	info, err := os.Lstat(full)
	if err != nil {
		return err
	}
	if info.IsDir() && !recursive {
		entries, err := os.ReadDir(full)
		if err != nil {
			return err
		}
		if len(entries) > 0 {
			return fmt.Errorf("directory is not empty; set recursive=true to delete it")
		}
	}
	return os.RemoveAll(full)
}
