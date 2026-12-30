import { useEffect, useRef, useState } from "react";
import type { ReactNode } from "react";
import { Check } from "lucide-react";
import { t as tr } from "../i18n";

export interface DropdownOption {
  value: string;
  label: string;
  /** Optional secondary line (time, counts, etc.). */
  hint?: string;
}

interface DropdownProps {
  trigger: ReactNode;
  options: DropdownOption[];
  value?: string;
  onSelect: (value: string) => void;
  triggerClassName?: string;
  className?: string;
  title?: string;
  ariaLabel?: string;
  disabled?: boolean;
  emptyText?: string;
}

/**
 * Lightweight themed dropdown used where a native <select> popup would look
 * out of place (native option menus cannot be styled on Windows/Chrome).
 */
export function Dropdown({
  trigger,
  options,
  value,
  onSelect,
  triggerClassName,
  className,
  title,
  ariaLabel,
  disabled,
  emptyText,
}: DropdownProps) {
  const [open, setOpen] = useState(false);
  const wrapRef = useRef<HTMLDivElement | null>(null);
  const btnRef = useRef<HTMLButtonElement | null>(null);

  useEffect(() => {
    if (!open) return;
    const onPointerDown = (ev: MouseEvent | TouchEvent) => {
      if (wrapRef.current && !wrapRef.current.contains(ev.target as Node)) setOpen(false);
    };
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        ev.stopPropagation();
        setOpen(false);
        btnRef.current?.focus();
      }
    };
    document.addEventListener("mousedown", onPointerDown);
    document.addEventListener("touchstart", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("mousedown", onPointerDown);
      document.removeEventListener("touchstart", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [open]);

  useEffect(() => {
    if (disabled) setOpen(false);
  }, [disabled]);

  return (
    <div
      ref={wrapRef}
      className={"dropdown" + (open ? " open" : "") + (className ? " " + className : "")}
    >
      <button
        ref={btnRef}
        type="button"
        className={"dropdown-trigger" + (triggerClassName ? " " + triggerClassName : "")}
        title={title}
        aria-label={ariaLabel}
        aria-haspopup="listbox"
        aria-expanded={open}
        disabled={disabled}
        onClick={() => setOpen((v) => !v)}
      >
        {trigger}
      </button>
      {open ? (
        <div className="dropdown-menu" role="listbox" aria-label={ariaLabel}>
          {options.length ? (
            options.map((o) => {
              const active = value !== undefined && o.value === value;
              return (
                <button
                  key={o.value}
                  type="button"
                  role="option"
                  aria-selected={active}
                  className={"dropdown-item" + (active ? " active" : "")}
                  onClick={() => {
                    setOpen(false);
                    onSelect(o.value);
                  }}
                >
                  <span className="dropdown-item-text">
                    <span className="dropdown-item-label">{o.label}</span>
                    {o.hint ? <span className="dropdown-item-hint">{o.hint}</span> : null}
                  </span>
                  {active ? <Check size={13} aria-hidden="true" /> : null}
                </button>
              );
            })
          ) : (
            <div className="dropdown-empty">{emptyText || tr("暂无选项")}</div>
          )}
        </div>
      ) : null}
    </div>
  );
}
