// Package docgen generates and extracts text from office documents and PDFs
// using only the standard library (docx/xlsx/pptx are zip+XML, PDF text uses
// content stream extraction).
package docgen

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"encoding/xml"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
)

const maxDocBytes = 20 << 20

// Generate renders content into the format implied by filename's extension.
// Markdown/plain text is written verbatim; lines become paragraphs/slides,
// CSV rows become spreadsheet cells.
func Generate(filename, content string) ([]byte, error) {
	ext := strings.ToLower(path.Ext(filename))
	switch ext {
	case ".txt", ".md", ".csv", ".json", ".html", ".xml", ".yaml", ".yml":
		return []byte(content), nil
	case ".docx":
		return buildDocx(content)
	case ".xlsx":
		return buildXlsx(content)
	case ".pptx":
		return buildPptx(content)
	case ".pdf":
		return buildPDF(content), nil
	default:
		return nil, fmt.Errorf("unsupported document format %q", ext)
	}
}

func xmlEsc(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func zipBytes(files map[string]string, order []string) ([]byte, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range order {
		f, err := zw.Create(name)
		if err != nil {
			return nil, err
		}
		if _, err := f.Write([]byte(files[name])); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func buildDocx(content string) ([]byte, error) {
	var body strings.Builder
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		body.WriteString(`<w:p><w:r><w:t xml:space="preserve">`)
		body.WriteString(xmlEsc(line))
		body.WriteString(`</w:t></w:r></w:p>`)
	}
	doc := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>` + body.String() + `</w:body></w:document>`
	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/word/document.xml" ContentType="application/vnd.openxmlformats-officedocument.wordprocessingml.document.main+xml"/></Types>`
	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/></Relationships>`
	files := map[string]string{"[Content_Types].xml": ct, "_rels/.rels": rels, "word/document.xml": doc}
	return zipBytes(files, []string{"[Content_Types].xml", "_rels/.rels", "word/document.xml"})
}

func parseTable(content string) [][]string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	sep := ","
	if strings.Contains(lines[0], "\t") {
		sep = "\t"
	}
	var rows [][]string
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if sep == "," {
			rows = append(rows, splitCSV(line))
		} else {
			rows = append(rows, strings.Split(line, sep))
		}
	}
	return rows
}

func splitCSV(line string) []string {
	var out []string
	var cur strings.Builder
	inQ := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case c == '"':
			if inQ && i+1 < len(line) && line[i+1] == '"' {
				cur.WriteByte('"')
				i++
			} else {
				inQ = !inQ
			}
		case c == ',' && !inQ:
			out = append(out, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	out = append(out, cur.String())
	return out
}

func colName(i int) string {
	name := ""
	for i >= 0 {
		name = string(rune('A'+i%26)) + name
		i = i/26 - 1
	}
	return name
}

func buildXlsx(content string) ([]byte, error) {
	rows := parseTable(content)
	var sb strings.Builder
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for r, row := range rows {
		fmt.Fprintf(&sb, `<row r="%d">`, r+1)
		for c, val := range row {
			ref := fmt.Sprintf("%s%d", colName(c), r+1)
			if _, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil && strings.TrimSpace(val) != "" {
				fmt.Fprintf(&sb, `<c r="%s"><v>%s</v></c>`, ref, strings.TrimSpace(val))
			} else {
				fmt.Fprintf(&sb, `<c r="%s" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, ref, xmlEsc(val))
			}
		}
		sb.WriteString(`</row>`)
	}
	sb.WriteString(`</sheetData></worksheet>`)
	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`
	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`
	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Sheet1" sheetId="1" r:id="rId1"/></sheets></workbook>`
	wbrels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`
	files := map[string]string{
		"[Content_Types].xml": ct, "_rels/.rels": rels, "xl/workbook.xml": wb,
		"xl/_rels/workbook.xml.rels": wbrels, "xl/worksheets/sheet1.xml": sb.String(),
	}
	return zipBytes(files, []string{"[Content_Types].xml", "_rels/.rels", "xl/workbook.xml", "xl/_rels/workbook.xml.rels", "xl/worksheets/sheet1.xml"})
}

func buildPptx(content string) ([]byte, error) {
	slides := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n---\n")
	if len(slides) == 0 {
		slides = []string{content}
	}
	var ct strings.Builder
	ct.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/ppt/presentation.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.presentation.main+xml"/>`)
	var pres strings.Builder
	pres.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><p:presentation xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><p:sldIdLst>`)
	var prels strings.Builder
	prels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	var slideRels strings.Builder
	slideRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	files := map[string]string{}
	var order []string
	for i, s := range slides {
		n := i + 1
		lines := strings.Split(s, "\n")
		title := strings.TrimSpace(strings.TrimLeft(lines[0], "# "))
		var paras strings.Builder
		for _, l := range lines[1:] {
			if strings.TrimSpace(l) == "" {
				continue
			}
			paras.WriteString(`<a:p><a:r><a:t>` + xmlEsc(strings.TrimSpace(strings.TrimLeft(l, "-* "))) + `</a:t></a:r></a:p>`)
		}
		slide := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree><p:nvGrpSpPr><p:cNvPr id="1" name=""/><p:cNvGrpSpPr/><p:nvPr/></p:nvGrpSpPr><p:grpSpPr/><p:sp><p:nvSpPr><p:cNvPr id="2" name="Title"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="274638"/><a:ext cx="8229600" cy="1143000"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/><a:p><a:r><a:rPr lang="zh-CN" sz="3200"/><a:t>` + xmlEsc(title) + `</a:t></a:r></a:p></p:txBody></p:sp><p:sp><p:nvSpPr><p:cNvPr id="3" name="Content"/><p:cNvSpPr><a:spLocks noGrp="1"/></p:cNvSpPr><p:nvPr/></p:nvSpPr><p:spPr><a:xfrm><a:off x="457200" y="1600200"/><a:ext cx="8229600" cy="4525963"/></a:xfrm><a:prstGeom prst="rect"><a:avLst/></a:prstGeom></p:spPr><p:txBody><a:bodyPr/><a:lstStyle/>` + paras.String() + `</p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
		files[fmt.Sprintf("ppt/slides/slide%d.xml", n)] = slide
		order = append(order, fmt.Sprintf("ppt/slides/slide%d.xml", n))
		fmt.Fprintf(&pres, `<p:sldId id="%d" r:id="rId%d"/>`, 255+n, n)
		fmt.Fprintf(&prels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slide" Target="slides/slide%d.xml"/>`, n, n)
		fmt.Fprintf(&slideRels, `<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/slideLayout" Target="../slideLayouts/slideLayout1.xml"/>`, n)
		fmt.Fprintf(&ct, `<Override PartName="/ppt/slides/slide%d.xml" ContentType="application/vnd.openxmlformats-officedocument.presentationml.slide+xml"/>`, n)
		files[fmt.Sprintf("ppt/slides/_rels/slide%d.xml.rels", n)] = slideRels.String()
		slideRels.Reset()
		slideRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`)
	}
	pres.WriteString(`</p:sldIdLst></p:presentation>`)
	prels.WriteString(`</Relationships>`)
	ct.WriteString(`</Types>`)
	files["ppt/presentation.xml"] = pres.String()
	files["ppt/_rels/presentation.xml.rels"] = prels.String()
	files["[Content_Types].xml"] = ct.String()
	order = append([]string{"[Content_Types].xml"}, order...)
	return zipBytes(files, order)
}

func pdfEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r < 32 || r > 126 {
			b.WriteByte('?')
			continue
		}
		if r == '(' || r == ')' || r == '\\' {
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// hasNonASCII reports whether s contains characters that need the CJK font.
func hasNonASCII(s string) bool {
	for _, r := range s {
		if r > 126 {
			return true
		}
	}
	return false
}

// pdfHexUTF16 encodes s as a PDF hex string of UTF-16BE code units so the
// predefined UniGB-UCS2-H CMap can map CJK characters to glyphs.
func pdfHexUTF16(s string) string {
	var b strings.Builder
	b.WriteByte('<')
	for _, r := range s {
		if r > 0xFFFF {
			r -= 0x10000
			fmt.Fprintf(&b, "%04X%04X", 0xD800+(r>>10), 0xDC00+(r&0x3FF))
			continue
		}
		fmt.Fprintf(&b, "%04X", r)
	}
	b.WriteByte('>')
	return b.String()
}

func buildPDF(content string) []byte {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	if len(lines) > 60 {
		lines = lines[:60]
	}
	var stream strings.Builder
	stream.WriteString("BT 50 780 Td 14 TL\n")
	for i, l := range lines {
		r := []rune(l)
		if len(r) > 95 {
			r = r[:95]
		}
		line := string(r)
		if hasNonASCII(line) {
			stream.WriteString("/F2 11 Tf " + pdfHexUTF16(line) + " Tj")
		} else {
			stream.WriteString("/F1 11 Tf (" + pdfEscape(line) + ") Tj")
		}
		if i < len(lines)-1 {
			stream.WriteString(" T*")
		}
		stream.WriteString("\n")
	}
	stream.WriteString("ET")
	s := stream.String()
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 4 0 R /F2 6 0 R >> >> /Contents 5 0 R >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(s), s),
		"<< /Type /Font /Subtype /Type0 /BaseFont /STSong-Light /Encoding /UniGB-UCS2-H /DescendantFonts [7 0 R] >>",
		"<< /Type /Font /Subtype /CIDFontType0 /BaseFont /STSong-Light /CIDSystemInfo << /Registry (Adobe) /Ordering (GB1) /Supplement 2 >> /FontDescriptor 8 0 R /DW 1000 >>",
		"<< /Type /FontDescriptor /FontName /STSong-Light /Flags 4 /FontBBox [-25 -254 1000 880] /ItalicAngle 0 /Ascent 880 /Descent -254 /CapHeight 880 /StemV 93 >>",
	}
	var out bytes.Buffer
	out.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return out.Bytes()
}

// Extract returns plain text from txt/md/csv/html/docx/xlsx/pptx/pdf bytes.
func Extract(filename string, data []byte) (string, error) {
	if len(data) > maxDocBytes {
		return "", fmt.Errorf("file exceeds %d bytes", maxDocBytes)
	}
	ext := strings.ToLower(path.Ext(filename))
	switch ext {
	case ".docx":
		return extractZipXML(data, "word/document.xml", "w:t", "w:p")
	case ".xlsx":
		return extractXLSX(data)
	case ".pptx":
		return extractPPTX(data)
	case ".pdf":
		return extractPDF(data)
	case ".html", ".htm":
		text := regexp.MustCompile(`(?s)<[^>]*>`).ReplaceAllString(data2s(data), " ")
		return normalizeSpace(text), nil
	default:
		return string(data), nil
	}
}

func data2s(b []byte) string { return string(b) }

func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func readZipFile(zr *zip.Reader, name string) ([]byte, bool) {
	for _, f := range zr.File {
		if f.Name == name {
			rc, err := f.Open()
			if err != nil {
				return nil, false
			}
			defer rc.Close()
			b, _ := io.ReadAll(io.LimitReader(rc, maxDocBytes))
			return b, true
		}
	}
	return nil, false
}

func extractXMLTexts(data []byte, tags ...string) []string {
	dec := xml.NewDecoder(bytes.NewReader(data))
	want := map[string]bool{}
	for _, t := range tags {
		want[t] = true
	}
	var out []string
	var cur strings.Builder
	in := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if want[t.Name.Local] {
				in = true
				cur.Reset()
			}
		case xml.EndElement:
			if want[t.Name.Local] {
				if in {
					out = append(out, cur.String())
				}
				in = false
			}
		case xml.CharData:
			if in {
				cur.Write(t)
			}
		}
	}
	return out
}

func extractZipXML(data []byte, member string, runTag, paraTag string) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	raw, ok := readZipFile(zr, member)
	if !ok {
		return "", fmt.Errorf("%s not found in archive", member)
	}
	// Paragraph-aware: split on paragraph tags and join run text.
	runLocal := runTag
	if i := strings.LastIndex(runTag, ":"); i >= 0 {
		runLocal = runTag[i+1:]
	}
	paraClose := strings.TrimPrefix(paraTag, "/")
	if i := strings.LastIndex(paraClose, ":"); i >= 0 {
		paraClose = paraClose[i+1:]
	}
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var b strings.Builder
	var para strings.Builder
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if t.Name.Local == runLocal {
				var s string
				if err := dec.DecodeElement(&s, &t); err == nil {
					para.WriteString(s)
				}
			}
		case xml.EndElement:
			if t.Name.Local == paraClose && para.Len() > 0 {
				b.WriteString(para.String())
				b.WriteByte('\n')
				para.Reset()
			}
		}
	}
	if para.Len() > 0 {
		b.WriteString(para.String())
	}
	return strings.TrimSpace(b.String()), nil
}

func extractXLSX(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	var shared []string
	if raw, ok := readZipFile(zr, "xl/sharedStrings.xml"); ok {
		shared = extractXMLTexts(raw, "t")
	}
	var b strings.Builder
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, "xl/worksheets/sheet") || !strings.HasSuffix(f.Name, ".xml") {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		raw, _ := io.ReadAll(io.LimitReader(rc, maxDocBytes))
		rc.Close()
		dec := xml.NewDecoder(bytes.NewReader(raw))
		row := []string{}
		var cellType string
		var cellVal string
		inCell := false
		inV := false
		for {
			tok, err := dec.Token()
			if err != nil {
				break
			}
			switch t := tok.(type) {
			case xml.StartElement:
				switch t.Name.Local {
				case "row":
					row = row[:0]
				case "c":
					inCell = true
					cellType, cellVal = "", ""
					for _, a := range t.Attr {
						if a.Name.Local == "t" {
							cellType = a.Value
						}
					}
				case "v", "t":
					inV = true
				}
			case xml.EndElement:
				switch t.Name.Local {
				case "row":
					b.WriteString(strings.Join(row, "\t") + "\n")
				case "c":
					if cellType == "s" {
						if idx, err := strconv.Atoi(strings.TrimSpace(cellVal)); err == nil && idx >= 0 && idx < len(shared) {
							cellVal = shared[idx]
						}
					}
					row = append(row, cellVal)
					inCell = false
				case "v", "t":
					inV = false
				}
			case xml.CharData:
				if inCell && inV {
					cellVal += string(t)
				}
			}
		}
	}
	return strings.TrimSpace(b.String()), nil
}

func extractPPTX(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", err
	}
	var names []string
	for _, f := range zr.File {
		if regexp.MustCompile(`^ppt/slides/slide\d+\.xml$`).MatchString(f.Name) {
			names = append(names, f.Name)
		}
	}
	// numeric order
	sortSlideNames(names)
	var b strings.Builder
	for i, n := range names {
		raw, ok := readZipFile(zr, n)
		if !ok {
			continue
		}
		texts := extractXMLTexts(raw, "t")
		fmt.Fprintf(&b, "--- Slide %d ---\n%s\n", i+1, strings.Join(texts, "\n"))
	}
	return strings.TrimSpace(b.String()), nil
}

func sortSlideNames(names []string) {
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && slideNum(names[j]) < slideNum(names[j-1]); j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
}

func slideNum(n string) int {
	re := regexp.MustCompile(`(\d+)\.xml$`)
	m := re.FindStringSubmatch(n)
	if len(m) == 2 {
		v, _ := strconv.Atoi(m[1])
		return v
	}
	return 0
}

var (
	reStream    = regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\n?endstream`)
	rePDFTextOp = regexp.MustCompile(`(?:\((?:\\.|[^\\)])*\)|<[0-9A-Fa-f\s]+>)\s*Tj|\[(?:[^\]]*)\]\s*TJ`)
	rePDFStr    = regexp.MustCompile(`\((?:\\.|[^\\)])*\)|<[0-9A-Fa-f\s]+>`)
	reFlate     = regexp.MustCompile(`/Filter\s*\[?\s*/FlateDecode`)
)

func extractPDF(data []byte) (string, error) {
	var b strings.Builder
	for _, m := range reStream.FindAllSubmatch(data, -1) {
		raw := m[1]
		var content []byte
		if zr, err := zlib.NewReader(bytes.NewReader(raw)); err == nil {
			dec, _ := io.ReadAll(io.LimitReader(zr, 4<<20))
			zr.Close()
			content = dec
		} else {
			content = raw
		}
		if !bytes.Contains(content, []byte("Tj")) && !bytes.Contains(content, []byte("TJ")) {
			continue
		}
		for _, op := range rePDFTextOp.FindAll(content, -1) {
			var line strings.Builder
			for _, s := range rePDFStr.FindAll(op, -1) {
				if len(s) >= 2 && s[0] == '<' {
					line.WriteString(decodePDFHex(string(s[1 : len(s)-1])))
					continue
				}
				line.WriteString(unescapePDF(string(s[1 : len(s)-1])))
			}
			if line.Len() > 0 {
				b.WriteString(line.String())
				b.WriteByte('\n')
			}
		}
	}
	return strings.TrimSpace(b.String()), nil
}

// decodePDFHex converts the content of a <....> PDF string (UTF-16BE) to text.
func decodePDFHex(hexStr string) string {
	clean := strings.Map(func(r rune) rune {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F') {
			return r
		}
		return -1
	}, hexStr)
	for len(clean)%4 != 0 {
		clean += "0"
	}
	var b strings.Builder
	for i := 0; i+4 <= len(clean); i += 4 {
		v, err := strconv.ParseUint(clean[i:i+4], 16, 32)
		if err != nil {
			continue
		}
		r := rune(v)
		if r >= 0xD800 && r <= 0xDBFF && i+8 <= len(clean) {
			if lo, err := strconv.ParseUint(clean[i+4:i+8], 16, 32); err == nil && lo >= 0xDC00 && lo <= 0xDFFF {
				r = 0x10000 + ((r - 0xD800) << 10) + (rune(lo) - 0xDC00)
				i += 4
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

func unescapePDF(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 >= len(s) {
			b.WriteByte(s[i])
			continue
		}
		i++
		switch s[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '(', ')', '\\':
			b.WriteByte(s[i])
		default:
			if s[i] >= '0' && s[i] <= '7' {
				v := int(s[i] - '0')
				for k := 0; k < 2 && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '7'; k++ {
					i++
					v = v*8 + int(s[i]-'0')
				}
				b.WriteByte(byte(v))
			} else {
				b.WriteByte(s[i])
			}
		}
	}
	return b.String()
}
