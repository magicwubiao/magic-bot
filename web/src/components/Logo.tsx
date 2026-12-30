import { useId } from "react";

/**
 * Slashed-orbit mark inspired by the Grok emblem: a gradient ring crossed by a
 * diagonal stroke. Rendered on a rounded charcoal tile so it works on any surface.
 */
export function LogoMark({ tile = true }: { tile?: boolean }) {
  const id = useId().replace(/[:]/g, "");
  const gradient = `logo-grad-${id}`;
  return (
    <svg viewBox="0 0 32 32" aria-hidden="true" focusable="false">
      <defs>
        <linearGradient id={gradient} x1="4" y1="4" x2="28" y2="28" gradientUnits="userSpaceOnUse">
          <stop stopColor="#818cf8" />
          <stop offset="0.5" stopColor="#c084fc" />
          <stop offset="1" stopColor="#fb923c" />
        </linearGradient>
      </defs>
      {tile ? <rect x="0.5" y="0.5" width="31" height="31" rx="9" fill="#111114" /> : null}
      <circle cx="16" cy="16" r="9.4" fill="none" stroke={`url(#${gradient})`} strokeWidth="2.6" />
      <path d="M20.4 8.8 11.6 23.2" stroke="currentColor" strokeWidth="2.8" strokeLinecap="round" />
    </svg>
  );
}
