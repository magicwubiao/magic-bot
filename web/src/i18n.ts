import { useSyncExternalStore } from "react";
import { EN } from "./i18n.en";

export type Lang = "zh" | "en";
export type TParams = Record<string, string | number>;

const STORAGE_KEY = "mb-lang";
const listeners = new Set<() => void>();

function normalize(input: string | null | undefined): Lang | null {
  if (!input) return null;
  const v = input.toLowerCase();
  if (v.startsWith("zh")) return "zh";
  if (v.startsWith("en")) return "en";
  return null;
}

function detectLang(): Lang {
  try {
    const saved = normalize(localStorage.getItem(STORAGE_KEY));
    if (saved) return saved;
  } catch {
    /* storage may be unavailable */
  }
  if (typeof navigator !== "undefined" && normalize(navigator.language) === "en") return "en";
  return "zh";
}

let currentLang: Lang = typeof window !== "undefined" ? detectLang() : "zh";

function applyDocumentLang(lang: Lang) {
  if (typeof document === "undefined") return;
  document.documentElement.lang = lang === "zh" ? "zh-CN" : "en";
  document.documentElement.dataset.lang = lang;
}

export function getLang(): Lang {
  return currentLang;
}

export function setLang(lang: Lang) {
  if (lang !== "zh" && lang !== "en") return;
  if (lang === currentLang) return;
  currentLang = lang;
  applyDocumentLang(lang);
  try {
    localStorage.setItem(STORAGE_KEY, lang);
  } catch {
    /* ignore */
  }
  listeners.forEach((fn) => fn());
}

export function toggleLang(): Lang {
  setLang(currentLang === "zh" ? "en" : "zh");
  return currentLang;
}

function subscribeLang(fn: () => void): () => void {
  listeners.add(fn);
  return () => {
    listeners.delete(fn);
  };
}

/** Subscribe a component to language changes. */
export function useLang(): Lang {
  return useSyncExternalStore(subscribeLang, getLang, () => "zh" as Lang);
}

function interpolate(tpl: string, params?: TParams): string {
  if (!params) return tpl;
  return tpl.replace(/\{(\w+)\}/g, (_, key: string) => {
    const value = params[key];
    return value === undefined ? "{" + key + "}" : String(value);
  });
}

/**
 * Translate a message. The key is the Chinese source string; English lives in
 * `i18n.en.ts`. Missing entries fall back to the source text.
 */
export function t(key: string, params?: TParams): string {
  if (currentLang === "zh") return interpolate(key, params);
  const entry = EN[key];
  if (entry === undefined) return interpolate(key, params);
  const tpl = typeof entry === "string" ? entry : Number(params?.n) === 1 ? entry.one : entry.other;
  return interpolate(tpl, params);
}

applyDocumentLang(currentLang);
