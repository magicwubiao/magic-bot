import { t as tr, useLang } from "../i18n";
import { createElement, memo, useMemo, useState } from "react";
import type { ReactNode } from "react";
import { Check, Copy } from "lucide-react";
import { copyText } from "../utils";

type Block =
  | { type: "code"; lang: string; code: string }
  | { type: "heading"; level: number; text: string }
  | { type: "hr" }
  | { type: "quote"; blocks: Block[] }
  | { type: "list"; ordered: boolean; start: number; items: ListItem[] }
  | { type: "table"; head: string[]; rows: string[][] }
  | { type: "para"; text: string };

interface ListItem {
  text: string;
  children: Block[];
}

const LIST_RE = /^( *)([-*+]|\d{1,9}[.)])\s+(.*)$/;
const FENCE_RE = /^ {0,3}(`{3,}|~{3,})\s*([^\s`]*)\s*$/;
const HEADING_RE = /^ {0,3}(#{1,6})\s+(.*?)\s*#*\s*$/;
const HR_RE = /^ {0,3}([-*_])(\s*\1){2,}\s*$/;
const QUOTE_RE = /^ {0,3}>\s?/;
const TABLE_SEP_RE = /^ {0,3}\|?\s*:?-{2,}:?\s*(\|\s*:?-{2,}:?\s*)+\|?\s*$/;

function listMatch(line: string) {
  return LIST_RE.exec(line);
}

function isBlockStart(line: string): boolean {
  return (
    FENCE_RE.test(line) ||
    HEADING_RE.test(line) ||
    HR_RE.test(line) ||
    QUOTE_RE.test(line) ||
    LIST_RE.test(line)
  );
}

function splitRow(line: string): string[] {
  let s = line.trim();
  if (s.startsWith("|")) s = s.slice(1);
  if (s.endsWith("|")) s = s.slice(0, -1);
  return s.split("|").map((c) => c.trim());
}

function parseList(lines: string[], start: number): [Block, number] {
  const first = listMatch(lines[start])!;
  const baseIndent = first[1].length;
  const ordered = /\d/.test(first[2]);
  const startNum = ordered ? parseInt(first[2], 10) || 1 : 1;
  const items: ListItem[] = [];
  let i = start;
  while (i < lines.length) {
    const line = lines[i];
    const m = listMatch(line);
    if (m) {
      const indent = m[1].length;
      const isOrd = /\d/.test(m[2]);
      if (indent < baseIndent) break;
      if (indent > baseIndent) {
        if (items.length) {
          const [child, next] = parseList(lines, i);
          items[items.length - 1].children.push(child);
          i = next;
        } else {
          i++;
        }
        continue;
      }
      if (isOrd !== ordered) break;
      items.push({ text: m[3], children: [] });
      i++;
      continue;
    }
    if (!line.trim()) {
      // A blank line continues the list only if another item follows.
      let j = i + 1;
      while (j < lines.length && !lines[j].trim()) j++;
      const nm = j < lines.length ? listMatch(lines[j]) : null;
      if (nm) {
        const nIndent = nm[1].length;
        const nOrd = /\d/.test(nm[2]);
        if (nIndent > baseIndent || (nIndent === baseIndent && nOrd === ordered)) {
          i = j;
          continue;
        }
      }
      break;
    }
    const indent = line.length - line.trimStart().length;
    const last = items[items.length - 1];
    if (last && (indent > baseIndent || !isBlockStart(line))) {
      last.text += "\n" + line.trim();
      i++;
      continue;
    }
    break;
  }
  return [{ type: "list", ordered, start: startNum, items }, i];
}

function parseBlocks(src: string): Block[] {
  const lines = src.replace(/\r\n?/g, "\n").replace(/\t/g, "  ").split("\n");
  const blocks: Block[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (!line.trim()) {
      i++;
      continue;
    }
    const fence = FENCE_RE.exec(line);
    if (fence) {
      const marker = fence[1][0];
      const closeRe = new RegExp("^ {0,3}" + (marker === "`" ? "`" : "~") + "{3,}\\s*$");
      const codeLines: string[] = [];
      i++;
      while (i < lines.length && !closeRe.test(lines[i])) {
        codeLines.push(lines[i]);
        i++;
      }
      if (i < lines.length) i++;
      blocks.push({ type: "code", lang: fence[2] || "", code: codeLines.join("\n") });
      continue;
    }
    const heading = HEADING_RE.exec(line);
    if (heading) {
      blocks.push({ type: "heading", level: heading[1].length, text: heading[2] });
      i++;
      continue;
    }
    if (HR_RE.test(line)) {
      blocks.push({ type: "hr" });
      i++;
      continue;
    }
    if (QUOTE_RE.test(line)) {
      const qLines: string[] = [];
      while (i < lines.length && QUOTE_RE.test(lines[i])) {
        qLines.push(lines[i].replace(QUOTE_RE, ""));
        i++;
      }
      blocks.push({ type: "quote", blocks: parseBlocks(qLines.join("\n")) });
      continue;
    }
    if (line.includes("|") && i + 1 < lines.length && TABLE_SEP_RE.test(lines[i + 1])) {
      const head = splitRow(line);
      i += 2;
      const rows: string[][] = [];
      while (i < lines.length && lines[i].trim() && lines[i].includes("|")) {
        rows.push(splitRow(lines[i]));
        i++;
      }
      blocks.push({ type: "table", head, rows });
      continue;
    }
    if (listMatch(line)) {
      const [list, next] = parseList(lines, i);
      blocks.push(list);
      i = next;
      continue;
    }
    const para: string[] = [line];
    i++;
    while (
      i < lines.length &&
      lines[i].trim() &&
      !isBlockStart(lines[i]) &&
      !(lines[i].includes("|") && i + 1 < lines.length && TABLE_SEP_RE.test(lines[i + 1]))
    ) {
      para.push(lines[i]);
      i++;
    }
    blocks.push({ type: "para", text: para.join("\n") });
  }
  return blocks;
}

function safeUrl(raw: string): string | null {
  const url = raw.trim();
  if (/^(https?:\/\/|mailto:)/i.test(url)) return url;
  return null;
}

function linkify(text: string, keyPrefix: string): ReactNode[] {
  const re = /https?:\/\/[^\s<>"'，。；：！？、）】》]+/g;
  const out: ReactNode[] = [];
  let last = 0;
  let k = 0;
  let m: RegExpExecArray | null;
  while ((m = re.exec(text))) {
    const full = m[0];
    let url = full;
    while (/[.,;:!?)\]]$/.test(url)) url = url.slice(0, -1);
    if (url.length <= 8) continue;
    if (m.index > last) out.push(text.slice(last, m.index));
    out.push(
      <a key={keyPrefix + "-u" + k++} href={url} target="_blank" rel="noopener noreferrer">
        {url}
      </a>,
    );
    last = m.index + url.length;
    re.lastIndex = last;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

function renderInline(text: string, keyPrefix: string): ReactNode[] {
  const out: ReactNode[] = [];
  let plain = "";
  let i = 0;
  let k = 0;
  const flush = () => {
    if (!plain) return;
    out.push(...linkify(plain, keyPrefix + "-p" + k++));
    plain = "";
  };
  while (i < text.length) {
    const rest = text.slice(i);
    const ch = rest[0];
    if (ch === "\\" && i + 1 < text.length && /[\\`*_~[\]()#>+\-.!]/.test(text[i + 1])) {
      plain += text[i + 1];
      i += 2;
      continue;
    }
    if (ch === "`") {
      const m = /^(`+)([\s\S]*?)\1(?!`)/.exec(rest);
      if (m) {
        flush();
        let code = m[2];
        if (code.length > 2 && code.startsWith(" ") && code.endsWith(" ")) code = code.slice(1, -1);
        out.push(<code key={keyPrefix + "-c" + k++}>{code}</code>);
        i += m[0].length;
        continue;
      }
    }
    if (ch === "[" || (ch === "!" && rest[1] === "[")) {
      const m = /^!?\[([^\]]*)\]\(([^)\s]+)(?:\s+"[^"]*")?\)/.exec(rest);
      if (m) {
        flush();
        const url = safeUrl(m[2]);
        const key = keyPrefix + "-a" + k++;
        if (url) {
          out.push(
            <a key={key} href={url} target="_blank" rel="noopener noreferrer">
              {m[1] ? renderInline(m[1], key + "i") : url}
            </a>,
          );
        } else {
          out.push(<span key={key}>{m[1] || m[2]}</span>);
        }
        i += m[0].length;
        continue;
      }
    }
    if (ch === "*" || ch === "_") {
      const double = rest.startsWith(ch + ch);
      if (double) {
        const m = /^(\*\*|__)(?=\S)([\s\S]*?\S)\1/.exec(rest);
        if (m) {
          flush();
          const key = keyPrefix + "-b" + k++;
          out.push(<strong key={key}>{renderInline(m[2], key + "i")}</strong>);
          i += m[0].length;
          continue;
        }
      } else if (!(ch === "_" && i > 0 && /\w/.test(text[i - 1]))) {
        const m = /^(\*|_)(?=\S)([\s\S]*?\S)\1/.exec(rest);
        if (m) {
          flush();
          const key = keyPrefix + "-i" + k++;
          out.push(<em key={key}>{renderInline(m[2], key + "i")}</em>);
          i += m[0].length;
          continue;
        }
      }
    }
    if (ch === "~" && rest.startsWith("~~")) {
      const m = /^~~(?=\S)([\s\S]*?\S)~~/.exec(rest);
      if (m) {
        flush();
        const key = keyPrefix + "-s" + k++;
        out.push(<del key={key}>{renderInline(m[1], key + "i")}</del>);
        i += m[0].length;
        continue;
      }
    }
    if (ch === "\n") {
      flush();
      out.push(<br key={keyPrefix + "-br" + k++} />);
      i++;
      continue;
    }
    plain += ch;
    i++;
  }
  flush();
  return out;
}

function CodeBlock({ lang, code }: { lang: string; code: string }) {
  const [copied, setCopied] = useState(false);
  async function onCopy() {
    const ok = await copyText(code);
    if (!ok) return;
    setCopied(true);
    window.setTimeout(() => setCopied(false), 1600);
  }
  return (
    <div className="md-code">
      <div className="md-code-head">
        <span className="md-lang">{lang || "text"}</span>
        <button type="button" className="md-copy" onClick={() => void onCopy()} title={tr("复制代码")}>
          {copied ? <Check size={13} aria-hidden="true" /> : <Copy size={13} aria-hidden="true" />}
          {copied ? tr("已复制") : tr("复制")}
        </button>
      </div>
      <pre>
        <code>{code}</code>
      </pre>
    </div>
  );
}

function renderListItemContent(text: string, keyPrefix: string): ReactNode[] {
  const task = /^\[([ xX])\]\s+(.*)$/.exec(text);
  if (task) {
    const done = task[1].toLowerCase() === "x";
    return [
      <span key={keyPrefix + "-task"} className={"md-task" + (done ? " done" : "")} aria-hidden="true">
        {done ? "✓" : ""}
      </span>,
      ...renderInline(task[2], keyPrefix),
    ];
  }
  return renderInline(text, keyPrefix);
}

function renderBlock(b: Block, key: string, tight = false, caret = false): ReactNode {
  switch (b.type) {
    case "code":
      return <CodeBlock key={key} lang={b.lang} code={b.code} />;
    case "heading": {
      const level = Math.min(6, Math.max(1, b.level));
      return createElement(
        "h" + level,
        { key, className: "md-h md-h" + level },
        renderInline(b.text, key),
      );
    }
    case "hr":
      return <hr key={key} />;
    case "quote":
      return (
        <blockquote key={key}>
          {b.blocks.map((child, idx) => renderBlock(child, key + "-q" + idx, tight))}
        </blockquote>
      );
    case "list": {
      const children: ReactNode[] = [];
      b.items.forEach((item, idx) => {
        const ik = key + "-li" + idx;
        children.push(
          <li key={ik}>
            {renderListItemContent(item.text, ik)}
            {item.children.map((child, ci) => renderBlock(child, ik + "-c" + ci, tight))}
          </li>,
        );
      });
      if (b.ordered) {
        return (
          <ol key={key} start={b.start !== 1 ? b.start : undefined}>
            {children}
          </ol>
        );
      }
      return <ul key={key}>{children}</ul>;
    }
    case "table":
      return (
        <div key={key} className="md-table-wrap">
          <table>
            <thead>
              <tr>
                {b.head.map((cell, ci) => (
                  <th key={ci}>{renderInline(cell, key + "-th" + ci)}</th>
                ))}
              </tr>
            </thead>
            <tbody>
              {b.rows.map((row, ri) => (
                <tr key={ri}>
                  {b.head.map((_, ci) => (
                    <td key={ci}>{renderInline(row[ci] ?? "", key + "-td" + ri + "-" + ci)}</td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    case "para":
      if (tight) return <span key={key}>{renderInline(b.text, key)}</span>;
      return (
        <p key={key}>
          {renderInline(b.text, key)}
          {caret ? <span className="stream-caret" aria-hidden="true" /> : null}
        </p>
      );
  }
}

export const Markdown = memo(function Markdown({
  text,
  caret = false,
}: {
  text: string;
  caret?: boolean;
}) {
  useLang();
  const blocks = useMemo(() => parseBlocks(text), [text]);
  const lastIsPara = blocks.length > 0 && blocks[blocks.length - 1].type === "para";
  return (
    <div className="md">
      {blocks.map((b, i) => renderBlock(b, "b" + i, false, caret && i === blocks.length - 1))}
      {caret && !lastIsPara ? <span className="stream-caret" aria-hidden="true" /> : null}
    </div>
  );
});
