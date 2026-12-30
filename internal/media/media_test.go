package media

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/tool"
	"github.com/magicwubiao/magic-bot/internal/workspace"
)

type fakeMedia struct {
	sttText   string
	audio     []byte
	audioMIME string
	img       []byte

	lastFilename string
	lastModel    string
	lastVoice    string
	lastPrompt   string
	lastSize     string
}

func (f *fakeMedia) Transcribe(_ context.Context, model, filename string, audio []byte) (string, error) {
	f.lastModel, f.lastFilename = model, filename
	return f.sttText, nil
}

func (f *fakeMedia) Speech(_ context.Context, model, voice, input string) ([]byte, string, error) {
	f.lastModel, f.lastVoice = model, voice
	return f.audio, f.audioMIME, nil
}

func (f *fakeMedia) GenerateImage(_ context.Context, model, prompt, size string) ([]byte, error) {
	f.lastModel, f.lastPrompt, f.lastSize = model, prompt, size
	return f.img, nil
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newWS(t *testing.T) *workspace.Workspace {
	t.Helper()
	ws, err := workspace.New(t.TempDir(), false, quietLogger())
	if err != nil {
		t.Fatalf("workspace.New: %v", err)
	}
	return ws
}

func names(tools []tool.Tool) []string {
	out := make([]string, 0, len(tools))
	for _, tl := range tools {
		out = append(out, tl.Name())
	}
	return out
}

func find(t *testing.T, tools []tool.Tool, name string) tool.Tool {
	t.Helper()
	for _, tl := range tools {
		if tl.Name() == name {
			return tl
		}
	}
	t.Fatalf("tool %q not registered in %v", name, names(tools))
	return nil
}

func has(tools []tool.Tool, name string) bool {
	for _, tl := range tools {
		if tl.Name() == name {
			return true
		}
	}
	return false
}

func TestToolsRegistrationDependsOnConfig(t *testing.T) {
	all := Models{STTModel: "whisper", TTSModel: "tts-1", TTSVoice: "nova", ImageModel: "dall-e"}
	fm := &fakeMedia{}

	// Client present and workspace present: image + tts + two document tools.
	got := names(New(fm, all, newWS(t), nil).Tools())
	for _, want := range []string{"image_generate", "text_to_speech", "read_document", "create_document"} {
		if !has(New(fm, all, newWS(t), nil).Tools(), want) {
			t.Errorf("expected tool %q in %v", want, got)
		}
	}

	// nil client: only document tools.
	noClient := names(New(nil, all, newWS(t), nil).Tools())
	if len(noClient) != 2 || noClient[0] != "read_document" || noClient[1] != "create_document" {
		t.Errorf("nil client tools = %v, want [read_document create_document]", noClient)
	}

	// Client without media model names: no media tools (doc tools only).
	bare := names(New(fm, Models{}, newWS(t), nil).Tools())
	if len(bare) != 2 || bare[0] != "read_document" {
		t.Errorf("empty models tools = %v, want document tools only", bare)
	}

	// No workspace: only image generation (the only model tool that can be
	// registered without a workspace? check behavior explicitly).
	noWS := names(New(fm, all, nil, nil).Tools())
	if len(noWS) != 1 || noWS[0] != "image_generate" {
		t.Errorf("nil workspace tools = %v, want [image_generate]", noWS)
	}

	// Only STT configured: STT has no dedicated tool, so only document tools.
	// (STT is used by the gateway to transcribe incoming voice messages.)
	sttOnly := names(New(fm, Models{STTModel: "whisper"}, newWS(t), nil).Tools())
	if len(sttOnly) != 2 {
		t.Errorf("stt-only tools = %v, want document tools only", sttOnly)
	}
}

func TestServiceGuardsAndDefaults(t *testing.T) {
	fm := &fakeMedia{sttText: "hello", audio: []byte("MP3"), audioMIME: "audio/mpeg", img: []byte("PNG")}
	models := Models{STTModel: "whisper-1", TTSModel: "tts-1", TTSVoice: "nova", ImageModel: "dall-e-3"}
	svc := New(fm, models, newWS(t), nil)

	if svc.Models() != models {
		t.Errorf("Models() = %+v, want %+v", svc.Models(), models)
	}

	text, err := svc.Transcribe(context.Background(), "voice.ogg", []byte("x"))
	if err != nil || text != "hello" {
		t.Fatalf("Transcribe = %q, %v", text, err)
	}
	if fm.lastModel != "whisper-1" || fm.lastFilename != "voice.ogg" {
		t.Errorf("Transcribe forwarded model=%q filename=%q", fm.lastModel, fm.lastFilename)
	}

	audio, mime, err := svc.Speech(context.Background(), "hi", "")
	if err != nil || string(audio) != "MP3" || mime != "audio/mpeg" {
		t.Fatalf("Speech = %q, %q, %v", audio, mime, err)
	}
	if fm.lastModel != "tts-1" || fm.lastVoice != "nova" {
		t.Errorf("Speech default voice: model=%q voice=%q, want tts-1/nova", fm.lastModel, fm.lastVoice)
	}
	if _, _, err := svc.Speech(context.Background(), "hi", "onyx"); err != nil {
		t.Fatalf("Speech explicit voice: %v", err)
	}
	if fm.lastVoice != "onyx" {
		t.Errorf("Speech explicit voice forwarded %q, want onyx", fm.lastVoice)
	}

	img, err := svc.GenerateImage(context.Background(), "a cat", "512x512")
	if err != nil || string(img) != "PNG" {
		t.Fatalf("GenerateImage = %q, %v", img, err)
	}
	if fm.lastModel != "dall-e-3" || fm.lastPrompt != "a cat" || fm.lastSize != "512x512" {
		t.Errorf("GenerateImage forwarded model=%q prompt=%q size=%q", fm.lastModel, fm.lastPrompt, fm.lastSize)
	}

	// Unconfigured service reports clear errors.
	un := New(nil, Models{}, newWS(t), nil)
	if _, err := un.Transcribe(context.Background(), "a.ogg", []byte("x")); err == nil || !strings.Contains(err.Error(), "stt_model") {
		t.Errorf("Transcribe unconfigured error = %v", err)
	}
	if _, _, err := un.Speech(context.Background(), "x", ""); err == nil || !strings.Contains(err.Error(), "tts_model") {
		t.Errorf("Speech unconfigured error = %v", err)
	}
	if _, err := un.GenerateImage(context.Background(), "x", ""); err == nil || !strings.Contains(err.Error(), "image_model") {
		t.Errorf("GenerateImage unconfigured error = %v", err)
	}
}

func TestImageToolSavesFileAndDetectsExtension(t *testing.T) {
	ws := newWS(t)
	fm := &fakeMedia{img: []byte("\xff\xd8\xff\xe0jpegdata")}
	svc := New(fm, Models{ImageModel: "img-1"}, ws, nil)
	toolImg := find(t, svc.Tools(), "image_generate")

	out, err := toolImg.Execute(context.Background(), json.RawMessage(`{"prompt":"sunset","size":"1024x1024"}`))
	if err != nil {
		t.Fatalf("image_generate: %v", err)
	}
	if !strings.Contains(out, "images/img-") || !strings.Contains(out, ".jpg") {
		t.Errorf("output should contain generated jpg path, got %q", out)
	}
	if fm.lastPrompt != "sunset" || fm.lastSize != "1024x1024" || fm.lastModel != "img-1" {
		t.Errorf("forwarded prompt=%q size=%q model=%q", fm.lastPrompt, fm.lastSize, fm.lastModel)
	}
	// The JPEG magic bytes should have selected .jpg; verify file exists.
	idx := strings.Index(out, "images/")
	end := strings.Index(out[idx:], ".jpg")
	if idx < 0 || end < 0 {
		t.Fatalf("cannot parse saved path from %q", out)
	}
	saved := filepath.Join(ws.Root, filepath.FromSlash(out[idx:idx+end+len(".jpg")]))
	data, err := os.ReadFile(saved)
	if err != nil {
		t.Fatalf("read saved image: %v", err)
	}
	if string(data) != string(fm.img) {
		t.Errorf("saved image bytes differ")
	}

	// Explicit filename is honored.
	out, err = toolImg.Execute(context.Background(), json.RawMessage(`{"prompt":"x","filename":"art/custom.png"}`))
	if err != nil {
		t.Fatalf("image_generate custom filename: %v", err)
	}
	if !strings.Contains(out, "art/custom.png") {
		t.Errorf("output = %q, want art/custom.png", out)
	}
	if _, err := os.Stat(filepath.Join(ws.Root, "art", "custom.png")); err != nil {
		t.Errorf("custom image not saved: %v", err)
	}

	// Without workspace, the tool errors cleanly.
	noWS := New(fm, Models{ImageModel: "img-1"}, nil, nil)
	if _, err := find(t, noWS.Tools(), "image_generate").Execute(context.Background(), json.RawMessage(`{"prompt":"x"}`)); err == nil || !strings.Contains(err.Error(), "workspace") {
		t.Errorf("nil workspace error = %v", err)
	}
}

func TestTTSToolSavesAudio(t *testing.T) {
	ws := newWS(t)
	fm := &fakeMedia{audio: []byte("ID3mp3"), audioMIME: "audio/mpeg"}
	svc := New(fm, Models{TTSModel: "tts-1", TTSVoice: "alloy"}, ws, nil)
	tts := find(t, svc.Tools(), "text_to_speech")

	out, err := tts.Execute(context.Background(), json.RawMessage(`{"text":"你好"}`))
	if err != nil {
		t.Fatalf("text_to_speech: %v", err)
	}
	if !strings.Contains(out, "audio/tts-") || !strings.Contains(out, ".mp3") {
		t.Errorf("output = %q, want audio/tts-*.mp3", out)
	}
	if fm.lastVoice != "alloy" {
		t.Errorf("voice = %q, want fallback alloy", fm.lastVoice)
	}
	idx := strings.Index(out, "audio/")
	end := strings.Index(out[idx:], ".mp3")
	saved := filepath.Join(ws.Root, filepath.FromSlash(out[idx:idx+end+len(".mp3")]))
	data, err := os.ReadFile(saved)
	if err != nil {
		t.Fatalf("read saved audio: %v", err)
	}
	if string(data) != "ID3mp3" {
		t.Errorf("saved audio = %q", data)
	}

	if _, err := tts.Execute(context.Background(), json.RawMessage(`{"text":"hi","voice":"echo","filename":"speech/out.mp3"}`)); err != nil {
		t.Fatalf("text_to_speech custom: %v", err)
	}
	if fm.lastVoice != "echo" {
		t.Errorf("voice = %q, want echo", fm.lastVoice)
	}
	if _, err := os.Stat(filepath.Join(ws.Root, "speech", "out.mp3")); err != nil {
		t.Errorf("custom audio not saved: %v", err)
	}
}

func TestDocumentToolsRoundTrip(t *testing.T) {
	ws := newWS(t)
	svc := New(nil, Models{}, ws, nil)
	create := find(t, svc.Tools(), "create_document")
	read := find(t, svc.Tools(), "read_document")

	if _, err := create.Execute(context.Background(), json.RawMessage(`{"filename":"note.md","content":"第一行\n第二行"}`)); err != nil {
		t.Fatalf("create md: %v", err)
	}
	out, err := read.Execute(context.Background(), json.RawMessage(`{"path":"note.md"}`))
	if err != nil {
		t.Fatalf("read md: %v", err)
	}
	if !strings.Contains(out, "第一行") || !strings.Contains(out, "第二行") {
		t.Errorf("read md output = %q", out)
	}
	// Truncation by max_chars.
	out, err = read.Execute(context.Background(), json.RawMessage(`{"path":"note.md","max_chars":3}`))
	if err != nil {
		t.Fatalf("read md truncated: %v", err)
	}
	if !strings.HasPrefix(out, "第一行") || !strings.Contains(out, "(truncated)") {
		t.Errorf("truncated output = %q", out)
	}

	// docx generated then extracted.
	if _, err := create.Execute(context.Background(), json.RawMessage(`{"filename":"report.docx","content":"标题\n正文内容"}`)); err != nil {
		t.Fatalf("create docx: %v", err)
	}
	if _, err := os.Stat(filepath.Join(ws.Root, "report.docx")); err != nil {
		t.Errorf("docx not saved: %v", err)
	}
	out, err = read.Execute(context.Background(), json.RawMessage(`{"path":"report.docx"}`))
	if err != nil {
		t.Fatalf("read docx: %v", err)
	}
	if !strings.Contains(out, "正文内容") {
		t.Errorf("docx text = %q, want 正文内容", out)
	}

	// Reading a missing file errors.
	if _, err := read.Execute(context.Background(), json.RawMessage(`{"path":"missing.txt"}`)); err == nil {
		t.Error("read missing file should fail")
	}

	// Empty plain file yields the placeholder message.
	if _, err := ws.Save("empty.txt", []byte("   \n")); err != nil {
		t.Fatalf("save empty: %v", err)
	}
	out, err = read.Execute(context.Background(), json.RawMessage(`{"path":"empty.txt"}`))
	if err != nil {
		t.Fatalf("read empty: %v", err)
	}
	if !strings.Contains(out, "没有可提取的文本") {
		t.Errorf("empty read output = %q", out)
	}

	// Invalid JSON args error.
	if _, err := create.Execute(context.Background(), json.RawMessage(`{`)); err == nil {
		t.Error("invalid json should fail")
	}
}

func TestParseDocumentAndHelpers(t *testing.T) {
	text, err := ParseDocument("a.txt", []byte("hello"))
	if err != nil || text != "hello" {
		t.Errorf("ParseDocument txt = %q, %v", text, err)
	}
	if text, err := ParseDocument("a.html", []byte("<p>hi <b>there</b></p>")); err != nil || !strings.Contains(text, "hi") {
		t.Errorf("ParseDocument html = %q, %v", text, err)
	}
	if _, err := ParseDocument("bad.docx", []byte("not a zip")); err == nil {
		t.Error("ParseDocument corrupt docx should fail")
	}

	id := randID()
	if len(id) != 12 {
		t.Errorf("randID length = %d, want 12", len(id))
	}
	for _, c := range id {
		if !strings.ContainsRune("0123456789abcdef", c) {
			t.Errorf("randID %q contains non-hex %q", id, c)
		}
	}
	if randID() == randID() {
		t.Error("randID should not repeat")
	}

	root := filepath.Join("ws", "root")
	if got := relPath(root, filepath.Join(root, "a", "b.txt")); got != "a/b.txt" {
		t.Errorf("relPath = %q, want a/b.txt", got)
	}
	if got := relPath("", filepath.Join("x", "y")); got != filepath.Join("x", "y") {
		t.Errorf("relPath with empty root = %q", got)
	}
	if got := relPath(root, "elsewhere/z"); got != "elsewhere/z" {
		t.Errorf("relPath outside root = %q", got)
	}
}
