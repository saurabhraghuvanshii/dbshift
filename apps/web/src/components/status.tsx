import type { State } from "@/lib/health";

export const stateStyles: Record<
  State,
  { label: string; symbol: string; color: string }
> = {
  ok: { label: "OK", symbol: "✓", color: "text-good" },
  attention: { label: "Attention", symbol: "!", color: "text-warn" },
  down: { label: "Down", symbol: "✕", color: "text-bad" },
  unknown: { label: "Unknown", symbol: "?", color: "text-secondary" },
};

export function Status({ state }: { state: State }) {
  const { label, symbol, color } = stateStyles[state];
  return (
    <span className={`inline-flex items-center gap-2 ${color}`}>
      <span aria-hidden="true" className="w-3 text-center font-mono">
        {symbol}
      </span>
      {label}
    </span>
  );
}
