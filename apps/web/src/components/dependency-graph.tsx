import { dependencyGraph, seenLabels } from "@/lib/dependencies";
import type { Seen, ServerUse } from "@/lib/types";

const row = 40;
const width = 760;
const box = { application: 250, path: 170, server: 170, height: 28 };
const left = { path: 330, server: width - box.server - 1 };

const strokes: Record<Seen, { opacity: number; dash?: string }> = {
  connected: { opacity: 1 },
  recent: { opacity: 0.6 },
  stale: { opacity: 0.45, dash: "2 4" },
  never: { opacity: 0.45, dash: "2 4" },
};

const short = (text: string, length: number) =>
  text.length > length ? `${text.slice(0, length - 1)}…` : text;

function Box({
  x,
  y,
  width,
  label,
  note,
  noteColor = "fill-secondary",
  dashed = false,
}: {
  x: number;
  y: number;
  width: number;
  label: string;
  note?: string;
  noteColor?: string;
  dashed?: boolean;
}) {
  return (
    <g>
      <title>{note ? `${label}: ${note}` : label}</title>
      <rect
        x={x}
        y={y - box.height / 2}
        width={width}
        height={box.height}
        rx={6}
        className="fill-background stroke-line"
        strokeDasharray={dashed ? "4 3" : undefined}
      />
      <text x={x + 10} y={y + 4} className="fill-primary text-xs">
        {short(label, note ? 20 : 23)}
      </text>
      {note && (
        <text
          x={x + width - 10}
          y={y + 4}
          textAnchor="end"
          className={`${noteColor} text-xs`}
        >
          {note}
        </text>
      )}
    </g>
  );
}

/** Applications on the left, how they connect in the middle, the server on the right. */
export function DependencyGraph({ use }: { use: ServerUse }) {
  const { applications, paths, edges, hidden } = dependencyGraph(use);
  const height = Math.max(applications.length, paths.length, 1) * row;
  const place = (index: number, count: number) =>
    (height / count) * (index + 0.5);
  const applicationY = new Map(
    applications.map(({ key }, i) => [key, place(i, applications.length)]),
  );
  const pathY = new Map(paths.map((path, i) => [path, place(i, paths.length)]));
  const line = (x1: number, y1: number, x2: number, y2: number) => {
    const middle = (x1 + x2) / 2;
    return `M${x1},${y1} C${middle},${y1} ${middle},${y2} ${x2},${y2}`;
  };
  return (
    <figure className="border-line bg-panel mt-3 overflow-x-auto rounded-lg border p-4">
      <svg
        role="img"
        aria-label={`Who uses ${use.name}. The tables below have the same facts.`}
        viewBox={`0 0 ${width} ${height}`}
        width={width}
        height={height}
        className="mx-auto block max-w-none"
      >
        {edges.map(({ from, to, state }) => (
          <path
            key={`${from} ${to}`}
            d={line(
              box.application,
              applicationY.get(from) ?? 0,
              left.path,
              pathY.get(to) ?? 0,
            )}
            fill="none"
            className="stroke-secondary"
            strokeOpacity={strokes[state].opacity}
            strokeDasharray={strokes[state].dash}
          />
        ))}
        {paths.map((path) => (
          <path
            key={path}
            d={line(
              left.path + box.path,
              pathY.get(path) ?? 0,
              left.server,
              height / 2,
            )}
            fill="none"
            className="stroke-secondary"
          />
        ))}
        {applications.map(({ key, label, state, declared }) => (
          <Box
            key={key}
            x={1}
            y={applicationY.get(key) ?? 0}
            width={box.application}
            label={label}
            note={declared ? seenLabels[state] : "Undeclared"}
            noteColor={declared ? undefined : "fill-warn"}
            dashed={state === "never" || state === "stale"}
          />
        ))}
        {paths.map((path) => (
          <Box
            key={path}
            x={left.path}
            y={pathY.get(path) ?? 0}
            width={box.path}
            label={path}
          />
        ))}
        <Box
          x={left.server}
          y={height / 2}
          width={box.server}
          label={use.name}
        />
      </svg>
      <figcaption className="text-secondary mt-3 text-xs">
        Solid lines are connected now or were seen within seven days. Dotted
        ones are older.
        {hidden > 0 && ` ${hidden} more are only in the tables.`}
      </figcaption>
    </figure>
  );
}
