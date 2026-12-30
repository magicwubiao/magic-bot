// Package format renders model Markdown into platform-specific markup.
package format

import (
	"fmt"
	"html"
	"regexp"
	"strings"
)

var (
	reHeading     = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	reBullet      = regexp.MustCompile(`^(\s*)[-*+]\s+(.*)$`)
	reInlineCod   = regexp.MustCompile("`([^`\n]+)`")
	reLink        = regexp.MustCompile(`\[([^\]\n]+)\]\((https?://[^\s)]+)\)`)
	reBoldStar    = regexp.MustCompile(`\*\*([^*\n]+)\*\*`)
	reBoldUnder   = regexp.MustCompile(`__([^_\n]+)__`)
	reStrike      = regexp.MustCompile(`~~([^~\n]+)~~`)
	reItalic      = regexp.MustCompile(`\*([^*\n]+)\*`)
	rePlaceholder = regexp.MustCompile(`\x00(\d+)\x00`)
)

type stash struct{ items []string }

func (s *stash) put(v string) string {
	s.items = append(s.items, v)
	return fmt.Sprintf("\x00%d\x00", len(s.items)-1)
}

func (s *stash) restore(v string) string {
	return rePlaceholder.ReplaceAllStringFunc(v, func(m string) string {
		var idx int
		if _, err := fmt.Sscanf(m, "\x00%d\x00", &idx); err == nil && idx >= 0 && idx < len(s.items) {
			return s.items[idx]
		}
		return m
	})
}

// TelegramHTML converts Markdown to the HTML subset accepted by Telegram's
// sendMessage/editMessageText parse_mode=HTML.
func TelegramHTML(md string) string {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var out []string
	var code []string
	inCode := false
	flushCode := func() {
		if len(code) > 0 || inCode {
			out = append(out, "<pre>"+html.EscapeString(strings.Join(code, "\n"))+"</pre>")
		}
		code = nil
	}
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			if !inCode {
				inCode = true
				code = code[:0]
			} else {
				flushCode()
				inCode = false
			}
			continue
		}
		if inCode {
			code = append(code, line)
			continue
		}
		out = append(out, telegramLine(line))
	}
	if inCode {
		flushCode()
	}
	return strings.Join(out, "\n")
}

func telegramLine(line string) string {
	if m := reHeading.FindStringSubmatch(line); m != nil {
		return "<b>" + telegramInline(m[2]) + "</b>"
	}
	if m := reBullet.FindStringSubmatch(line); m != nil {
		return m[1] + "• " + telegramInline(m[2])
	}
	return telegramInline(line)
}

func telegramInline(line string) string {
	var st stash
	s := html.EscapeString(line)
	s = reInlineCod.ReplaceAllStringFunc(s, func(m string) string {
		return st.put("<code>" + m[1:len(m)-1] + "</code>")
	})
	s = reLink.ReplaceAllStringFunc(s, func(m string) string {
		sub := reLink.FindStringSubmatch(m)
		return st.put(`<a href="` + sub[2] + `">` + sub[1] + `</a>`)
	})
	s = reBoldStar.ReplaceAllString(s, "<b>${1}</b>")
	s = reBoldUnder.ReplaceAllString(s, "<b>${1}</b>")
	s = reStrike.ReplaceAllString(s, "<s>${1}</s>")
	s = reItalic.ReplaceAllString(s, "<i>${1}</i>")
	return st.restore(s)
}

// SlackMrkdwn converts Markdown to Slack's mrkdwn dialect.
func SlackMrkdwn(md string) string {
	lines := strings.Split(strings.ReplaceAll(md, "\r\n", "\n"), "\n")
	var out []string
	var code []string
	inCode := false
	flushCode := func() {
		if len(code) > 0 || inCode {
			out = append(out, "```\n"+slackEscape(strings.Join(code, "\n"))+"\n```")
		}
		code = nil
	}
	for _, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			if !inCode {
				inCode = true
				code = code[:0]
			} else {
				flushCode()
				inCode = false
			}
			continue
		}
		if inCode {
			code = append(code, line)
			continue
		}
		out = append(out, slackLine(line))
	}
	if inCode {
		flushCode()
	}
	return strings.Join(out, "\n")
}

func slackLine(line string) string {
	if m := reHeading.FindStringSubmatch(line); m != nil {
		return "*" + slackInline(m[2]) + "*"
	}
	if m := reBullet.FindStringSubmatch(line); m != nil {
		return m[1] + "• " + slackInline(m[2])
	}
	return slackInline(line)
}

func slackInline(line string) string {
	var st stash
	// Inline code first (on raw input) so its content is only Slack-escaped.
	s := reInlineCod.ReplaceAllStringFunc(line, func(m string) string {
		return st.put("`" + slackEscape(m[1:len(m)-1]) + "`")
	})
	s = reLink.ReplaceAllStringFunc(s, func(m string) string {
		sub := reLink.FindStringSubmatch(m)
		return st.put("<" + slackEscape(sub[2]) + "|" + slackEscape(sub[1]) + ">")
	})
	s = slackEscape(s)
	s = reBoldStar.ReplaceAllStringFunc(s, func(m string) string {
		return st.put("*" + m[2:len(m)-2] + "*")
	})
	s = reBoldUnder.ReplaceAllStringFunc(s, func(m string) string {
		return st.put("*" + m[2:len(m)-2] + "*")
	})
	s = reStrike.ReplaceAllString(s, "~${1}~")
	s = reItalic.ReplaceAllStringFunc(s, func(m string) string {
		inner := m[1 : len(m)-1]
		// Do not treat list bullets or lone asterisks as italics.
		if strings.TrimSpace(inner) == "" {
			return m
		}
		return st.put("_" + inner + "_")
	})
	return st.restore(s)
}

func slackEscape(s string) string {
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return s
}
