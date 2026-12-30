// Package media adds speech-to-text, text-to-speech, image generation and
// document parsing/generation tools backed by an OpenAI-compatible provider.
package media

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/magicwubiao/magic-bot/internal/docgen"
	"github.com/magicwubiao/magic-bot/internal/llm"
	"github.com/magicwubiao/magic-bot/internal/tool"
	"github.com/magicwubiao/magic-bot/internal/workspace"
)

// Models names the media models of a provider (any may be empty).
type Models struct {
	STTModel   string
	TTSModel   string
	TTSVoice   string
	ImageModel string
}

// Service binds a media-capable LLM client to a bot workspace.
type Service struct {
	client llm.MediaClient
	models Models
	ws     *workspace.Workspace
	log    *slog.Logger
}

// New creates a media service. client may be nil (tools will report the
// feature as unconfigured).
func New(client llm.MediaClient, models Models, ws *workspace.Workspace, logger *slog.Logger) *Service {
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{client: client, models: models, ws: ws, log: logger}
}

// Models returns the configured media model names.
func (s *Service) Models() Models { return s.models }

// Transcribe converts audio bytes to text.
func (s *Service) Transcribe(ctx context.Context, filename string, audio []byte) (string, error) {
	if s.client == nil || s.models.STTModel == "" {
		return "", fmt.Errorf("speech-to-text is not configured (set provider.stt_model)")
	}
	return s.client.Transcribe(ctx, s.models.STTModel, filename, audio)
}

// Speech converts text to audio bytes and a MIME type.
func (s *Service) Speech(ctx context.Context, text, voice string) ([]byte, string, error) {
	if s.client == nil || s.models.TTSModel == "" {
		return nil, "", fmt.Errorf("text-to-speech is not configured (set provider.tts_model)")
	}
	if voice == "" {
		voice = s.models.TTSVoice
	}
	return s.client.Speech(ctx, s.models.TTSModel, voice, text)
}

// GenerateImage creates an image from a prompt.
func (s *Service) GenerateImage(ctx context.Context, prompt, size string) ([]byte, error) {
	if s.client == nil || s.models.ImageModel == "" {
		return nil, fmt.Errorf("image generation is not configured (set provider.image_model)")
	}
	return s.client.GenerateImage(ctx, s.models.ImageModel, prompt, size)
}

// Tools returns the media tools available to a bot.
func (s *Service) Tools() []tool.Tool {
	var out []tool.Tool
	if s.client != nil && s.models.ImageModel != "" {
		out = append(out, tool.NewFuncTool("image_generate", "根据文字描述生成图片并保存到工作区，返回文件路径（可用 workspace 文件让用户下载）。",
			json.RawMessage(`{"type":"object","properties":{"prompt":{"type":"string","description":"图片描述，越具体越好"},"size":{"type":"string","description":"如 1024x1024、1792x1024，默认 1024x1024"},"filename":{"type":"string","description":"可选，保存到工作区的相对路径（.png/.jpg）"}},"required":["prompt"]}`),
			func(ctx context.Context, args json.RawMessage) (string, error) {
				var in struct {
					Prompt   string `json:"prompt"`
					Size     string `json:"size"`
					Filename string `json:"filename"`
				}
				if err := json.Unmarshal(args, &in); err != nil {
					return "", err
				}
				if s.ws == nil {
					return "", fmt.Errorf("workspace is not configured")
				}
				data, err := s.GenerateImage(ctx, in.Prompt, in.Size)
				if err != nil {
					return "", err
				}
				name := strings.TrimSpace(in.Filename)
				if name == "" {
					ext := ".png"
					if len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 {
						ext = ".jpg"
					}
					name = "images/img-" + randID() + ext
				}
				full, err := s.ws.Save(name, data)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("图片已生成并保存：%s（%d bytes）", relPath(s.ws.Root, full), len(data)), nil
			}))
	}
	if s.client != nil && s.models.TTSModel != "" && s.ws != nil {
		out = append(out, tool.NewFuncTool("text_to_speech", "把一段文字合成为语音文件（mp3）并保存到工作区。",
			json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"},"voice":{"type":"string"},"filename":{"type":"string"}},"required":["text"]}`),
			func(ctx context.Context, args json.RawMessage) (string, error) {
				var in struct {
					Text     string `json:"text"`
					Voice    string `json:"voice"`
					Filename string `json:"filename"`
				}
				if err := json.Unmarshal(args, &in); err != nil {
					return "", err
				}
				audio, _, err := s.Speech(ctx, in.Text, in.Voice)
				if err != nil {
					return "", err
				}
				name := strings.TrimSpace(in.Filename)
				if name == "" {
					name = "audio/tts-" + randID() + ".mp3"
				}
				full, err := s.ws.Save(name, audio)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("语音已生成：%s（%d bytes）", relPath(s.ws.Root, full), len(audio)), nil
			}))
	}
	if s.ws != nil {
		out = append(out, tool.NewFuncTool("read_document", "读取工作区中的文档并提取文本：支持 txt/md/csv/html/json/docx/xlsx/pptx/pdf。",
			json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"max_chars":{"type":"integer"}},"required":["path"]}`),
			func(_ context.Context, args json.RawMessage) (string, error) {
				var in struct {
					Path     string `json:"path"`
					MaxChars int    `json:"max_chars"`
				}
				if err := json.Unmarshal(args, &in); err != nil {
					return "", err
				}
				data, err := s.ws.ReadBytes(in.Path, 20<<20)
				if err != nil {
					return "", err
				}
				text, err := ParseDocument(in.Path, data)
				if err != nil {
					return "", err
				}
				limit := in.MaxChars
				if limit <= 0 || limit > 20000 {
					limit = 12000
				}
				if r := []rune(text); len(r) > limit {
					text = string(r[:limit]) + "\n...(truncated)"
				}
				if strings.TrimSpace(text) == "" {
					return "(文档没有可提取的文本)", nil
				}
				return text, nil
			}))
		out = append(out, tool.NewFuncTool("create_document", "在工作区生成文档文件：md/txt/csv/html/json 直接写入，docx/xlsx/pptx/pdf 按内容生成（docx/pdf 每行一段；xlsx 按 CSV/Tab 分列；pptx 用单独一行 --- 分页）。",
			json.RawMessage(`{"type":"object","properties":{"filename":{"type":"string","description":"如 report.docx / slides.pptx / data.xlsx / note.md"},"content":{"type":"string","description":"文档内容"}},"required":["filename","content"]}`),
			func(_ context.Context, args json.RawMessage) (string, error) {
				var in struct {
					Filename string `json:"filename"`
					Content  string `json:"content"`
				}
				if err := json.Unmarshal(args, &in); err != nil {
					return "", err
				}
				data, err := docgen.Generate(in.Filename, in.Content)
				if err != nil {
					return "", err
				}
				full, err := s.ws.Save(in.Filename, data)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("文档已生成：%s（%d bytes）", relPath(s.ws.Root, full), len(data)), nil
			}))
	}
	return out
}

// ParseDocument extracts plain text from a document by filename extension.
func ParseDocument(filename string, data []byte) (string, error) {
	return docgen.Extract(filename, data)
}

func randID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func relPath(root, full string) string {
	if root != "" && strings.HasPrefix(full, root) {
		return filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(full, root), string(filepath.Separator)))
	}
	return full
}
