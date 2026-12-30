package docgen

import (
	"bytes"
	"strings"
	"testing"
)

func TestGenerateExtractRoundTrip(t *testing.T) {
	cases := []struct {
		name    string
		file    string
		content string
		want    []string
	}{
		{"docx", "report.docx", "第一行标题\n第二行 <tag> & stuff\n第三行", []string{"第一行标题", "第二行 <tag> & stuff", "第三行"}},
		{"xlsx", "sheet.xlsx", "名称,数量\nalpha,12\n\"a,b\",c", []string{"名称", "数量", "alpha", "12", "a,b", "c"}},
		{"pptx", "deck.pptx", "# 标题\n- 要点一\n- 要点二\n---\n第二页\n内容", []string{"标题", "要点一", "要点二", "第二页", "内容"}},
		{"pdf", "doc.pdf", "Hello PDF\nSecond line (with parens)", []string{"Hello PDF", "Second line (with parens)"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			data, err := Generate(c.file, c.content)
			if err != nil {
				t.Fatalf("Generate: %v", err)
			}
			if len(data) == 0 {
				t.Fatal("Generate produced no bytes")
			}
			text, err := Extract(c.file, data)
			if err != nil {
				t.Fatalf("Extract: %v", err)
			}
			for _, w := range c.want {
				if !strings.Contains(text, w) {
					t.Errorf("extracted text missing %q:\n%s", w, text)
				}
			}
		})
	}
}

func TestGeneratePlainFormats(t *testing.T) {
	for _, f := range []string{"a.txt", "a.md", "a.csv", "a.json", "a.html", "a.xml", "a.yaml", "a.yml"} {
		out, err := Generate(f, "line1\nline2")
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if string(out) != "line1\nline2" {
			t.Errorf("%s: content changed: %q", f, out)
		}
	}
	if _, err := Generate("a.exe", "x"); err == nil {
		t.Error("unsupported extension should error")
	}
}

func TestExtractHTMLStripsTags(t *testing.T) {
	out, err := Extract("page.html", []byte("<html><body><h1>Title</h1><p>Body</p></body></html>"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Title") || !strings.Contains(out, "Body") || strings.Contains(out, "<h1>") {
		t.Errorf("html extract = %q", out)
	}
}

func TestExtractRejectsCorruptArchive(t *testing.T) {
	if _, err := Extract("bad.docx", []byte("not a zip")); err == nil {
		t.Error("corrupt docx should error")
	}
	if _, err := Extract("bad.xlsx", []byte("not a zip")); err == nil {
		t.Error("corrupt xlsx should error")
	}
}

func TestSplitCSVAndColName(t *testing.T) {
	row := splitCSV(`a,"b,c","d""e"`)
	if len(row) != 3 || row[0] != "a" || row[1] != "b,c" || row[2] != `d"e` {
		t.Fatalf("splitCSV = %#v", row)
	}
	if got := colName(0); got != "A" {
		t.Errorf("colName(0) = %q", got)
	}
	if got := colName(26); got != "AA" {
		t.Errorf("colName(26) = %q", got)
	}
}

func TestPDFCJK(t *testing.T) {
	content := "中文标题\nMixed 中英文 line\nEmoji 😀 end"
	data, err := Generate("cn.pdf", content)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if !bytes.Contains(data, []byte("/Subtype /Type0")) || !bytes.Contains(data, []byte("UniGB-UCS2-H")) {
		t.Fatal("expected Type0 CJK font objects in PDF")
	}
	text, err := Extract("cn.pdf", data)
	if err != nil {
		t.Fatalf("Extract: %v", err)
	}
	for _, w := range []string{"中文标题", "Mixed 中英文 line", "Emoji 😀 end"} {
		if !strings.Contains(text, w) {
			t.Errorf("extracted text missing %q:/n%s", w, text)
		}
	}
}
