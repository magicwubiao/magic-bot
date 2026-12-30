package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/tool"
)

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newWS(t *testing.T, allowExec bool) *Workspace {
	t.Helper()
	ws, err := New(t.TempDir(), allowExec, quietLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return ws
}

func toolByName(t *testing.T, tools []tool.Tool, name string) tool.Tool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("tool %q not registered", name)
	return nil
}

func TestResolveBlocksEscapes(t *testing.T) {
	ws := newWS(t, false)
	ok, err := ws.Resolve("notes/a.txt")
	if err != nil {
		t.Fatalf("Resolve valid path: %v", err)
	}
	if !strings.HasPrefix(ok, ws.Root) {
		t.Errorf("resolved outside root: %q (root %q)", ok, ws.Root)
	}
	root, _ := ws.Resolve(".")
	if root != ws.Root {
		t.Errorf("Resolve(.) = %q, want root %q", root, ws.Root)
	}
	for _, bad := range []string{"../secret", "..\\secret", "a/../../secret", "a\\..\\..\\secret"} {
		if _, err := ws.Resolve(bad); err == nil {
			t.Errorf("Resolve(%q) should fail", bad)
		}
	}
	for _, bad := range []string{"C:/Windows/win.ini", "C:\\Windows\\win.ini", "c:/windows/win.ini", "C:relative-drive", "//server/share/file"} {
		if _, err := ws.Resolve(bad); err == nil {
			t.Errorf("absolute or drive-qualified path %q should fail", bad)
		}
	}
}

func TestResolveBlocksSymlinkEscape(t *testing.T) {
	outside := t.TempDir()
	target := filepath.Join(outside, "secret.txt")
	if err := os.WriteFile(target, []byte("top secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	ws := newWS(t, false)
	link := filepath.Join(ws.Root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := ws.Resolve("link"); err == nil {
		t.Error("symlink pointing outside the workspace should be rejected")
	}
}

func TestFileToolsRoundTrip(t *testing.T) {
	ws := newWS(t, false)
	ctx := context.Background()
	tools := ws.Tools()
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name())
	}
	joined := strings.Join(names, ",")
	for _, want := range []string{"workspace_list", "workspace_read", "workspace_write", "workspace_delete"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("tool %q missing from %v", want, names)
		}
	}
	if strings.Contains(joined, "shell_exec") {
		t.Error("shell_exec must not be registered when allowExec is false")
	}

	write := toolByName(t, tools, "workspace_write")
	if _, err := write.Execute(ctx, json.RawMessage(`{"path":"docs/note.md","content":"hello "}`)); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := write.Execute(ctx, json.RawMessage(`{"path":"docs/note.md","content":"world","append":true}`)); err != nil {
		t.Fatalf("append: %v", err)
	}
	read := toolByName(t, tools, "workspace_read")
	out, err := read.Execute(ctx, json.RawMessage(`{"path":"docs/note.md"}`))
	if err != nil || out != "hello world" {
		t.Fatalf("read = (%q, %v)", out, err)
	}
	list := toolByName(t, tools, "workspace_list")
	out, err = list.Execute(ctx, json.RawMessage(`{"path":"docs"}`))
	if err != nil || !strings.Contains(out, "note.md") {
		t.Fatalf("list = (%q, %v)", out, err)
	}
	if _, err := read.Execute(ctx, json.RawMessage(`{"path":"../../etc/passwd"}`)); err == nil {
		t.Error("reading outside the workspace should fail")
	}

	del := toolByName(t, tools, "workspace_delete")
	if _, err := del.Execute(ctx, json.RawMessage(`{"path":"docs/note.md"}`)); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws.Root, "docs", "note.md")); !os.IsNotExist(err) {
		t.Errorf("file still exists after delete: %v", err)
	}
	if _, err := del.Execute(ctx, json.RawMessage(`{"path":"docs","recursive":true}`)); err != nil {
		t.Fatalf("delete empty dir: %v", err)
	}
}

func TestShellTool(t *testing.T) {
	ws := newWS(t, true)
	tools := ws.Tools()
	exec := toolByName(t, tools, "shell_exec")
	ctx := context.Background()
	out, err := exec.Execute(ctx, json.RawMessage(`{"command":"echo magicbot-shell"}`))
	if err != nil {
		t.Fatalf("shell: %v", err)
	}
	if !strings.Contains(out, "magicbot-shell") {
		t.Errorf("shell output = %q", out)
	}
	// The working directory must be the workspace.
	if _, err := exec.Execute(ctx, json.RawMessage(`{"command":"pwd","cwd":"../.."}`)); err == nil {
		t.Error("cwd escaping the workspace should fail")
	}
}

func TestSaveAndReadBytes(t *testing.T) {
	ws := newWS(t, false)
	full, err := ws.Save("media/x.bin", []byte{1, 2, 3})
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	if !strings.HasPrefix(full, ws.Root) {
		t.Errorf("Save path %q outside root", full)
	}
	data, err := ws.ReadBytes("media/x.bin", 10)
	if err != nil || len(data) != 3 {
		t.Fatalf("ReadBytes = (%v, %v)", data, err)
	}
	if _, err := ws.Save("../escape.bin", []byte{1}); err == nil {
		t.Error("Save outside root should fail")
	}
	if _, err := ws.ReadBytes("missing.bin", 10); err == nil {
		t.Error("ReadBytes missing should fail")
	}
}

func TestBrowserToolBlocksPrivateHosts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><head><title>Local</title></head><body>hello local</body></html>")
	}))
	defer srv.Close()

	ws := newWS(t, false)
	bt := toolByName(t, ws.Tools(), "browser_open")
	args := json.RawMessage(fmt.Sprintf(`{"url":%q}`, srv.URL))
	if _, err := bt.Execute(context.Background(), args); err == nil {
		t.Fatal("browser_open should refuse loopback hosts by default")
	}
	ws.SetAllowPrivateHosts(true)
	out, err := bt.Execute(context.Background(), args)
	if err != nil || !strings.Contains(out, "hello local") {
		t.Fatalf("browser_open with allow_private_hosts = (%q, %v)", out, err)
	}
}

func TestBwrapArgsMountsWorkspaceAfterTmpfs(t *testing.T) {
	root := filepath.Join(os.TempDir(), "TestShellTool", "001")
	dir := filepath.Join(root, "sub")
	args := bwrapArgs(root, dir, "echo hi")
	idx := func(pair ...string) int {
		for i := 0; i+len(pair) <= len(args); i++ {
			if strings.Join(args[i:i+len(pair)], "\x00") == strings.Join(pair, "\x00") {
				return i
			}
		}
		return -1
	}
	tmpfs := idx("--tmpfs", "/tmp")
	bind := idx("--bind", root, root)
	chdir := idx("--chdir", dir)
	if tmpfs < 0 || bind < 0 || chdir < 0 {
		t.Fatalf("missing mount/chdir args in %v", args)
	}
	if !(tmpfs < bind && bind < chdir) {
		t.Fatalf("bwrap must mount tmpfs before bind and chdir: %v", args)
	}
}
