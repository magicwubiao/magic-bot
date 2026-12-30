import { t as tr } from "../i18n";
import { fmtNum, fmtUSD } from "../utils";

interface BarChartProps {
  daily: Array<Record<string, unknown>>;
  field: string;
  money?: boolean;
  color?: string;
  label?: string;
}

export function BarChart({ daily, field, money, color, label }: BarChartProps) {
  if (!daily || !daily.length) return <div className="empty">{tr("暂无数据")}</div>;
  const W = 640;
  const H = 200;
  const padL = 52;
  const padR = 10;
  const padT = 14;
  const padB = 26;
  const vals = daily.map((d) => Number(d[field] || 0));
  const max = Math.max(...vals, 1e-9);
  const innerW = W - padL - padR;
  const innerH = H - padT - padB;
  const step = innerW / daily.length;
  const bw = Math.max(2, Math.min(30, step * 0.6));
  const every = Math.ceil(daily.length / 8);
  const fill = color || "var(--accent)";

  return (
    <svg viewBox={`0 0 ${W} ${H}`} className="chart" role="img" aria-label={label || field}>
      {[0, 1, 2].map((g) => {
        const gy = padT + (innerH * g) / 2;
        const gv = max * (1 - g / 2);
        const gl = money ? fmtUSD(gv) : fmtNum(Math.round(gv));
        return (
          <g key={g}>
            <line
              className="gridline"
              x1={padL}
              y1={gy.toFixed(1)}
              x2={W - padR}
              y2={gy.toFixed(1)}
            />
            <text x={padL - 6} y={(gy + 3).toFixed(1)} textAnchor="end">
              {gl}
            </text>
          </g>
        );
      })}
      {daily.map((d, i) => {
        const v = vals[i];
        const h = (innerH * v) / max;
        const x = padL + i * step + (step - bw) / 2;
        const y = padT + innerH - h;
        const valTxt = money ? fmtUSD(v) : fmtNum(v);
        return (
          <g key={i}>
            <rect
              x={x.toFixed(1)}
              y={y.toFixed(1)}
              width={bw.toFixed(1)}
              height={Math.max(0, h).toFixed(1)}
              rx={2}
              fill={fill}
              opacity={v > 0 ? 0.85 : 0.15}
            >
              <title>{`${String(d.day || "")} · ${valTxt}`}</title>
            </rect>
            {i % every === 0 || i === daily.length - 1 ? (
              <text x={(x + bw / 2).toFixed(1)} y={H - 8} textAnchor="middle">
                {String(d.day || "").slice(5)}
              </text>
            ) : null}
          </g>
        );
      })}
    </svg>
  );
}
