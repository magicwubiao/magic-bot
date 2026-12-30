import { t as tr } from "../i18n";
import { useEffect, useRef, useState } from "react";
import { AlertTriangle, X } from "lucide-react";

export interface ConfirmOptions {
  title?: string;
  message: string;
  confirmText?: string;
  cancelText?: string;
  danger?: boolean;
}

export interface PromptOptions extends ConfirmOptions {
  label?: string;
  placeholder?: string;
  defaultValue?: string;
  inputType?: string;
  required?: boolean;
}

type Pending =
  | { kind: "confirm"; opts: ConfirmOptions; resolve: (v: boolean) => void }
  | { kind: "prompt"; opts: PromptOptions; resolve: (v: string | null) => void };

let active: Pending | null = null;
let render: (p: Pending | null) => void = () => {};

function cancelActive() {
  const p = active;
  active = null;
  if (!p) return;
  if (p.kind === "confirm") p.resolve(false);
  else p.resolve(null);
}

export function confirmDialog(opts: ConfirmOptions | string): Promise<boolean> {
  const o = typeof opts === "string" ? { message: opts } : opts;
  cancelActive();
  return new Promise<boolean>((resolve) => {
    const p: Pending = { kind: "confirm", opts: o, resolve };
    active = p;
    render(p);
  });
}

export function promptDialog(opts: PromptOptions | string): Promise<string | null> {
  const o = typeof opts === "string" ? { message: opts } : opts;
  cancelActive();
  return new Promise<string | null>((resolve) => {
    const p: Pending = { kind: "prompt", opts: o, resolve };
    active = p;
    render(p);
  });
}

/** Renders the active confirm/prompt dialog. Mount once near the app root. */
export function DialogHost() {
  const [pending, setPending] = useState<Pending | null>(null);
  const [value, setValue] = useState("");
  const inputRef = useRef<HTMLInputElement | null>(null);
  const actionRef = useRef<HTMLButtonElement | null>(null);
  const boxRef = useRef<HTMLDivElement | null>(null);

  useEffect(() => {
    render = setPending;
    return () => {
      render = () => {};
      cancelActive();
    };
  }, []);

  useEffect(() => {
    if (!pending) return;
    setValue(pending.kind === "prompt" ? (pending.opts.defaultValue ?? "") : "");
    const focusTimer = window.setTimeout(() => {
      if (pending.kind === "prompt") {
        inputRef.current?.focus();
        inputRef.current?.select();
      } else {
        actionRef.current?.focus();
      }
    }, 0);
    return () => window.clearTimeout(focusTimer);
  }, [pending]);

  useEffect(() => {
    if (!pending) return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        settle(pending.kind === "confirm" ? false : null);
        return;
      }
      if (e.key === "Tab" && boxRef.current) {
        const nodes = boxRef.current.querySelectorAll<HTMLElement>(
          'button:not(:disabled), input:not(:disabled), [href], select, textarea',
        );
        if (!nodes.length) return;
        const first = nodes[0];
        const last = nodes[nodes.length - 1];
        if (e.shiftKey && document.activeElement === first) {
          e.preventDefault();
          last.focus();
        } else if (!e.shiftKey && document.activeElement === last) {
          e.preventDefault();
          first.focus();
        }
      }
    };
    document.addEventListener("keydown", onKey, true);
    return () => document.removeEventListener("keydown", onKey, true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pending]);

  function settle(result: boolean | string | null) {
    const p = active;
    active = null;
    render(null);
    if (!p) return;
    if (p.kind === "confirm") p.resolve(result === true);
    else p.resolve(typeof result === "string" ? result : null);
  }

  if (!pending) return null;

  const opts = pending.opts;
  const isPrompt = pending.kind === "prompt";
  const danger = !!opts.danger;
  const title = opts.title || (isPrompt ? tr("请输入") : tr("请确认"));
  const confirmText = opts.confirmText || (isPrompt ? tr("确定") : danger ? tr("删除") : tr("确定"));
  const cancelText = opts.cancelText || tr("取消");
  const promptOpts = isPrompt ? (opts as PromptOptions) : null;
  const promptMissing = !!promptOpts?.required && !value.trim();

  function submitPrompt() {
    if (!promptOpts) return;
    if (promptOpts.required && !value.trim()) return;
    settle(value);
  }

  return (
    <div
      className="dialog-backdrop"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) settle(isPrompt ? null : false);
      }}
    >
      <div
        className={"dialog" + (danger ? " danger" : "")}
        role="dialog"
        aria-modal="true"
        aria-labelledby="mb-dialog-title"
        ref={boxRef}
      >
        <div className="dialog-head">
          <h3 id="mb-dialog-title">
            {danger ? <AlertTriangle size={16} aria-hidden="true" /> : null}
            {title}
          </h3>
          <button
            type="button"
            className="icon-btn"
            aria-label={tr("关闭")}
            title={tr("关闭")}
            onClick={() => settle(isPrompt ? null : false)}
          >
            <X size={15} />
          </button>
        </div>
        {opts.message ? <div className="dialog-msg">{opts.message}</div> : null}
        {isPrompt ? (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              submitPrompt();
            }}
          >
            <div className="dialog-field">
              {promptOpts?.label ? <label htmlFor="mb-dialog-input">{promptOpts.label}</label> : null}
              <input
                id="mb-dialog-input"
                ref={inputRef}
                type={promptOpts?.inputType || "text"}
                value={value}
                placeholder={promptOpts?.placeholder || ""}
                onChange={(e) => setValue(e.target.value)}
              />
            </div>
            <div className="dialog-actions">
              <button type="button" className="btn ghost" onClick={() => settle(null)}>
                {cancelText}
              </button>
              <button
                type="submit"
                className={"btn" + (danger ? " danger" : "")}
                disabled={promptMissing}
                ref={actionRef}
              >
                {confirmText}
              </button>
            </div>
          </form>
        ) : (
          <div className="dialog-actions">
            <button type="button" className="btn ghost" onClick={() => settle(false)}>
              {cancelText}
            </button>
            <button
              type="button"
              className={"btn" + (danger ? " danger" : "")}
              ref={actionRef}
              onClick={() => settle(true)}
            >
              {confirmText}
            </button>
          </div>
        )}
      </div>
    </div>
  );
}
