import { t as tr } from "../i18n";
import { AlertCircle, CheckCircle2, Info } from "lucide-react";

export interface ToastItem {
  id: number;
  msg: string;
  kind: "ok" | "err" | "info";
}

interface ToastsProps {
  items: ToastItem[];
  onDismiss: (id: number) => void;
}

export function Toasts({ items, onDismiss }: ToastsProps) {
  if (!items.length) return null;
  return (
    <div className="toasts" role="status" aria-live="polite">
      {items.map((t) => (
        <div
          key={t.id}
          className={"toast" + (t.kind === "err" ? " err" : "")}
          onClick={() => onDismiss(t.id)}
          title={tr("点击关闭")}
        >
          {t.kind === "err" ? (
            <AlertCircle size={15} aria-hidden="true" />
          ) : t.kind === "ok" ? (
            <CheckCircle2 size={15} aria-hidden="true" />
          ) : (
            <Info size={15} aria-hidden="true" />
          )}
          <span>{t.msg}</span>
        </div>
      ))}
    </div>
  );
}
