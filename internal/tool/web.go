package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	webFetchMaxBody  = 2 << 20 // 2MB read cap
	webFetchDefault  = 4000    // default chars returned
	webFetchMaxChars = 20000
	defaultSearchURL = "https://html.duckduckgo.com/html/"
	toolUserAgent    = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/124.0 Safari/537.36"
	webSearchTimeout = 20 * time.Second
	webFetchTimeout  = 20 * time.Second
)

var (
	reDropBlocks = []*regexp.Regexp{
		regexp.MustCompile(`(?is)<script[^>]*>.*?</script>`),
		regexp.MustCompile(`(?is)<style[^>]*>.*?</style>`),
		regexp.MustCompile(`(?is)<noscript[^>]*>.*?</noscript>`),
		regexp.MustCompile(`(?is)<svg[^>]*>.*?</svg>`),
		regexp.MustCompile(`(?is)<head[^>]*>.*?</head>`),
		regexp.MustCompile(`(?is)<!--.*?-->`),
	}
	reBlockTag  = regexp.MustCompile(`(?i)</?(p|div|br|li|tr|h[1-6]|section|article|header|footer|blockquote|pre|table|ul|ol|form|nav|aside|main)[^>]*>`)
	reAnyTag    = regexp.MustCompile(`(?s)<[^>]*>`)
	reHSpace    = regexp.MustCompile(`[ \t\f\v\x{00a0}]+`)
	reBlankLine = regexp.MustCompile(`\n{3,}`)

	reAnchor = regexp.MustCompile(`(?is)<a\s+([^>]*)>(.*?)</a>`)
	reHref   = regexp.MustCompile(`(?i)href="([^"]+)"`)
)

// WebFetchTool fetches one URL and returns readable text. When client is nil
// a guarded client is used that refuses private/loopback/reserved addresses.
func WebFetchTool(client *http.Client) Tool {
	if client == nil {
		client = NewSafeHTTPClient(webFetchTimeout, false)
	}
	return NewFuncTool(
		"web_fetch",
		"抓取一个 http/https 网页并返回其可读文本（HTML 会被转为纯文本）。适合阅读搜索结果里的具体页面。",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"url": {"type": "string", "description": "要抓取的完整 http(s) URL"},
				"max_chars": {"type": "integer", "description": "最多返回的字符数，默认 4000，最大 20000"}
			},
			"required": ["url"]
		}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				URL      string `json:"url"`
				MaxChars int    `json:"max_chars"`
			}
			if err := decodeArgs(args, &in); err != nil {
				return "", err
			}
			return fetchURL(ctx, client, strings.TrimSpace(in.URL), in.MaxChars)
		},
	)
}

func fetchURL(ctx context.Context, client *http.Client, rawURL string, maxChars int) (string, error) {
	if rawURL == "" {
		return "", fmt.Errorf("url is required")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("invalid url %q (only http/https are allowed)", rawURL)
	}
	if maxChars <= 0 {
		maxChars = webFetchDefault
	}
	if maxChars > webFetchMaxChars {
		maxChars = webFetchMaxChars
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", toolUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json,text/plain,*/*")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, webFetchMaxBody))
	if err != nil {
		return "", fmt.Errorf("read body: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	text := string(body)
	if strings.Contains(ct, "html") || strings.Contains(ct, "xml") || (ct == "" && strings.Contains(strings.ToLower(text), "<html")) {
		text = htmlToText(text)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "（页面没有可读文本）", nil
	}
	return truncateRunes(text, maxChars), nil
}

// htmlToText strips scripts/styles/tags and collapses whitespace.
func htmlToText(s string) string {
	for _, re := range reDropBlocks {
		s = re.ReplaceAllString(s, " ")
	}
	s = reBlockTag.ReplaceAllString(s, "\n")
	s = reAnyTag.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(reHSpace.ReplaceAllString(line, " "))
		if line != "" {
			out = append(out, line)
		}
	}
	return reBlankLine.ReplaceAllString(strings.Join(out, "\n"), "\n\n")
}

// WebSearchTool searches the web via DuckDuckGo's HTML endpoint.
func WebSearchTool(client *http.Client, endpoint string) Tool {
	if client == nil {
		client = NewSafeHTTPClient(webSearchTimeout, false)
	}
	if strings.TrimSpace(endpoint) == "" {
		endpoint = defaultSearchURL
	}
	return NewFuncTool(
		"web_search",
		"搜索互联网，返回若干条结果（标题、链接、摘要）。需要最新信息或你不确定的事实时使用，随后可用 web_fetch 阅读具体页面。",
		json.RawMessage(`{
			"type": "object",
			"properties": {
				"query": {"type": "string", "description": "搜索关键词"},
				"count": {"type": "integer", "description": "返回结果条数，默认 5，最大 10"}
			},
			"required": ["query"]
		}`),
		func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Query string `json:"query"`
				Count int    `json:"count"`
			}
			if err := decodeArgs(args, &in); err != nil {
				return "", err
			}
			return searchWeb(ctx, client, endpoint, in.Query, in.Count)
		},
	)
}

func searchWeb(ctx context.Context, client *http.Client, endpoint, query string, count int) (string, error) {
	query = strings.TrimSpace(query)
	if query == "" {
		return "", fmt.Errorf("query is required")
	}
	if count <= 0 {
		count = 5
	}
	if count > 10 {
		count = 10
	}

	u, err := url.Parse(endpoint)
	if err != nil {
		return "", fmt.Errorf("bad search endpoint: %w", err)
	}
	q := u.Query()
	q.Set("q", query)
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", toolUserAgent)
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("search request failed: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 3<<20))
	if err != nil {
		return "", fmt.Errorf("read search response: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("search HTTP %d", resp.StatusCode)
	}
	return formatSearchResults(string(body), count), nil
}

type searchHit struct {
	title, url, snippet string
}

// parseSearchResults extracts results from a DuckDuckGo HTML page.
func parseSearchResults(page string) []searchHit {
	anchorMatches := reAnchor.FindAllStringSubmatch(page, -1)

	snippets := make([]string, 0, len(anchorMatches))
	for _, m := range anchorMatches {
		if strings.Contains(m[1], "result__snippet") {
			snippets = append(snippets, cleanInline(stripTags(m[2])))
		}
	}

	hits := make([]searchHit, 0, 10)
	for _, m := range anchorMatches {
		attrs, inner := m[1], m[2]
		if !strings.Contains(attrs, "result__a") {
			continue
		}
		hm := reHref.FindStringSubmatch(attrs)
		if hm == nil {
			continue
		}
		link := cleanSearchURL(hm[1])
		title := cleanInline(stripTags(inner))
		if title == "" || link == "" {
			continue
		}
		hit := searchHit{title: title, url: link}
		if i := len(hits); i < len(snippets) {
			hit.snippet = snippets[i]
		}
		hits = append(hits, hit)
	}
	return hits
}

func cleanSearchURL(raw string) string {
	raw = html.UnescapeString(strings.TrimSpace(raw))
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	if strings.Contains(raw, "uddg=") {
		if u, err := url.Parse(raw); err == nil {
			if target := u.Query().Get("uddg"); target != "" {
				return target
			}
		}
	}
	return raw
}

func formatSearchResults(page string, count int) string {
	hits := parseSearchResults(page)
	if len(hits) == 0 {
		return "没有搜索到结果（搜索服务可能暂时不可用，请换个关键词重试）。"
	}
	if len(hits) > count {
		hits = hits[:count]
	}
	var b strings.Builder
	for i, h := range hits {
		fmt.Fprintf(&b, "%d. %s\n   %s\n", i+1, h.title, h.url)
		if h.snippet != "" {
			fmt.Fprintf(&b, "   %s\n", h.snippet)
		}
	}
	return strings.TrimSpace(b.String())
}

func stripTags(s string) string {
	return reAnyTag.ReplaceAllString(s, " ")
}

func cleanInline(s string) string {
	return strings.TrimSpace(reHSpace.ReplaceAllString(html.UnescapeString(s), " "))
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "\n...(内容过长，已截断)"
}
