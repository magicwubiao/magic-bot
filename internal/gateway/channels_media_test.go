package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/magicwubiao/magic-bot/internal/docgen"
	"github.com/magicwubiao/magic-bot/internal/kb"
	"github.com/magicwubiao/magic-bot/internal/store"
)

func TestTelegramVoiceTranscription(t *testing.T) {
	var gotToken, gotAuthFile string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/getFile"):
			gotToken = r.URL.Path
			_, _ = io.WriteString(w, `{"ok":true,"result":{"file_path":"voice/f1.ogg"}}`)
		case strings.Contains(r.URL.Path, "/file/bot"):
			gotAuthFile = r.URL.Path
			_, _ = w.Write([]byte("ogg-bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var gotName string
	var gotData []byte
	tg := newTestTelegram(t, TelegramOptions{
		APIBase: srv.URL,
		Transcribe: func(_ context.Context, filename string, audio []byte) (string, error) {
			gotName, gotData = filename, audio
			return "这是一条语音", nil
		},
	})
	msg := &tgMessage{
		MessageID: 7,
		From:      &tgUser{ID: 555},
		Chat:      tgChat{ID: 555, Type: "private"},
		Voice:     &tgAudioFile{FileID: "v1", MimeType: "audio/ogg", FileSize: 9},
	}
	in, ok := tg.toInbound(msg)
	if !ok {
		t.Fatal("voice message without text should pass toInbound")
	}
	if err := tg.attachVoice(context.Background(), msg, &in); err != nil {
		t.Fatalf("attachVoice: %v", err)
	}
	if in.Text != "这是一条语音" {
		t.Fatalf("text = %q", in.Text)
	}
	if gotName != "voice.ogg" || string(gotData) != "ogg-bytes" {
		t.Fatalf("transcriber got name=%q data=%q", gotName, gotData)
	}
	if !strings.Contains(gotToken, "/getFile") || !strings.Contains(gotAuthFile, "voice/f1.ogg") {
		t.Fatalf("api calls = %q %q", gotToken, gotAuthFile)
	}

	// Caption plus voice appends the transcript.
	in2 := Inbound{Text: "帮我看下"}
	if err := tg.attachVoice(context.Background(), msg, &in2); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(in2.Text, "帮我看下") || !strings.Contains(in2.Text, "这是一条语音") {
		t.Fatalf("caption+voice text = %q", in2.Text)
	}

	// Without a transcriber the voice message yields an error and no text.
	tgNo := newTestTelegram(t, TelegramOptions{APIBase: srv.URL})
	in3 := Inbound{}
	if err := tgNo.attachVoice(context.Background(), msg, &in3); err == nil || in3.Text != "" {
		t.Fatalf("expected unconfigured error, text=%q", in3.Text)
	}
}

func TestFeishuImageDownload(t *testing.T) {
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3}
	var authHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/open-apis/auth/v3/tenant_access_token/internal":
			_, _ = io.WriteString(w, `{"code":0,"tenant_access_token":"tok-1","expire":7200}`)
		case "/open-apis/im/v1/messages/om_9/resources/img_key_1":
			authHeader = r.Header.Get("Authorization")
			if r.URL.Query().Get("type") != "image" {
				http.Error(w, "bad type", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	f := NewFeishu(FeishuOptions{AppID: "a", AppSecret: "s", APIBase: srv.URL, Logger: discardLogger()})
	var mu sync.Mutex
	var got []Inbound
	f.BindEmit(func(in Inbound) {
		mu.Lock()
		got = append(got, in)
		mu.Unlock()
	})
	event := `{
		"schema": "2.0",
		"header": {"event_id": "ev-img", "event_type": "im.message.receive_v1"},
		"event": {
			"sender": {"sender_id": {"open_id": "ou_user"}, "sender_type": "user"},
			"message": {
				"message_id": "om_9", "chat_id": "oc_9", "chat_type": "p2p",
				"message_type": "image", "content": "{\"image_key\":\"img_key_1\"}"
			}
		}
	}`
	req := httptest.NewRequest(http.MethodPost, "/webhook/feishu", strings.NewReader(event))
	status, _, _ := f.HandleRequest(req)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("emitted %d events", len(got))
	}
	in := got[0]
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	if len(in.Images) != 1 || in.Images[0] != want || in.Text != "" {
		t.Fatalf("inbound = %+v", in)
	}
	if authHeader != "Bearer tok-1" {
		t.Fatalf("auth header = %q", authHeader)
	}
}

func TestSlackFileShareImages(t *testing.T) {
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 9, 8, 7}
	var authHeader string
	fileSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(pngBytes)
	}))
	defer fileSrv.Close()

	s := NewSlack(SlackOptions{BotToken: "xoxb-test", Logger: discardLogger()})
	var mu sync.Mutex
	var got []Inbound
	s.BindEmit(func(in Inbound) {
		mu.Lock()
		got = append(got, in)
		mu.Unlock()
	})
	body := fmt.Sprintf(`{"type":"event_callback","event_id":"Ev1","event":{
		"type":"message","channel":"C1","channel_type":"im","user":"U1","text":"","ts":"100.1","subtype":"file_share",
		"files":[
			{"id":"F1","name":"pic.png","mimetype":"image/png","url_private":%q,"size":11},
			{"id":"F2","name":"doc.pdf","mimetype":"application/pdf","url_private":%q,"size":3}
		]}}`, fileSrv.URL+"/pic.png", fileSrv.URL+"/doc.pdf")
	req := httptest.NewRequest(http.MethodPost, "/webhook/slack", strings.NewReader(body))
	status, _, _ := s.HandleRequest(req)
	if status != http.StatusOK {
		t.Fatalf("status = %d", status)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("emitted %d events", len(got))
	}
	in := got[0]
	want := "data:image/png;base64," + base64.StdEncoding.EncodeToString(pngBytes)
	if len(in.Images) != 1 || in.Images[0] != want || in.Text != "" {
		t.Fatalf("inbound = %+v", in)
	}
	if authHeader != "Bearer xoxb-test" {
		t.Fatalf("auth header = %q", authHeader)
	}
}

func TestKBUploadExtractsOfficeAndPDF(t *testing.T) {
	var kbSvc *kb.Service
	p := newTestPlatform(t, func(o *HTTPServerOptions) {
		o.Knowledge = kb.New(o.DB, nil, "", discardLogger())
		kbSvc = o.Knowledge
	})
	_ = kbSvc
	admin := cookieHeader(registerFirstAdmin(t, p))
	rec := doRequest(t, p.srv, http.MethodPost, "/api/kb", `{"name":"docs"}`, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create kb = %d %s", rec.Code, rec.Body.String())
	}
	var kbResp struct {
		KnowledgeBase store.KnowledgeBase `json:"knowledge_base"`
	}
	decodeJSONBody(t, rec, &kbResp)
	docURL := fmt.Sprintf("/api/kb/%d/documents", kbResp.KnowledgeBase.ID)

	docx, err := docgen.Generate("guide.docx", "第一段：部署说明\n第二段：故障排查")
	if err != nil {
		t.Fatalf("generate docx: %v", err)
	}
	rec = multipartRequest(t, p.srv, docURL, nil, "file", "guide.docx", docx, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload docx = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "部署说明") {
		t.Fatalf("docx content not extracted: %s", rec.Body.String())
	}

	pdf, err := docgen.Generate("manual.pdf", "KeywordAlpha in PDF")
	if err != nil {
		t.Fatalf("generate pdf: %v", err)
	}
	rec = multipartRequest(t, p.srv, docURL, nil, "file", "manual.pdf", pdf, admin)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload pdf = %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "KeywordAlpha") {
		t.Fatalf("pdf content not extracted: %s", rec.Body.String())
	}

	// Unsupported binary formats are rejected clearly.
	rec = multipartRequest(t, p.srv, docURL, nil, "file", "blob.bin", []byte{0, 1, 2, 3}, admin)
	if rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("upload bin = %d %s", rec.Code, rec.Body.String())
	}
}

// Ensure multipart import stays used even if helper moves.
var _ = multipart.NewWriter
var _ = bytes.NewReader
var _ = filepath.Base
