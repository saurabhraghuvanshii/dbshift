"use client";

import { useState } from "react";
import { formatBytes } from "@/lib/format";
import { niceBytes, type Point } from "@/lib/servers";

const width = 440;
const height = 150;
const left = 74;
const right = 8;
const top = 8;
const bottom = 22;

const clock = (at: number) => new Date(at).toISOString().slice(11, 16);

/** One measured value over time. Each line is a stretch without gaps. */
export function Chart({
  title,
  note,
  lines,
  from,
  to,
  perSecond = false,
}: {
  title: string;
  note: string;
  lines: Point[][];
  from: number;
  to: number;
  perSecond?: boolean;
}) {
  const [hovered, setHovered] = useState<Point | null>(null);
  const points = lines.flat();
  const max = niceBytes(Math.max(0, ...points.map(({ value }) => value)));
  const x = (at: number) =>
    left + ((at - from) / (to - from)) * (width - left - right);
  const y = (value: number) =>
    height - bottom - (value / max) * (height - top - bottom);
  const show = (value: number) =>
    formatBytes(Math.round(value)) + (perSecond ? "/s" : "");
  const latest = points.at(-1);
  const seen = hovered ?? latest;
  return (
    <figure className="border-line bg-panel rounded-lg border p-4">
      <figcaption>
        <h3 className="text-sm">{title}</h3>
        <p className="text-secondary mt-1 text-xs">{note}</p>
        <p className="mt-2 text-sm">
          {seen ? (
            <>
              <span className="font-mono">{show(seen.value)}</span>{" "}
              <span className="text-secondary text-xs">
                at {clock(seen.at)} UTC
              </span>
            </>
          ) : (
            <span className="text-secondary">
              Nothing was measured in this time
            </span>
          )}
        </p>
      </figcaption>
      <svg
        viewBox={`0 0 ${width} ${height}`}
        role="img"
        aria-label={
          latest
            ? `${title}: latest ${show(latest.value)}, highest ${show(Math.max(...points.map((p) => p.value)))}`
            : `${title}: nothing measured`
        }
        className="mt-2 w-full"
        onPointerLeave={() => setHovered(null)}
        onPointerMove={(event) => {
          const box = event.currentTarget.getBoundingClientRect();
          const at = ((event.clientX - box.left) / box.width) * width;
          let nearest: Point | null = null;
          for (const point of points)
            if (
              !nearest ||
              Math.abs(x(point.at) - at) < Math.abs(x(nearest.at) - at)
            )
              nearest = point;
          setHovered(nearest);
        }}
      >
        {[0, max / 2, max].map((value) => (
          <g key={value}>
            <line
              x1={left}
              x2={width - right}
              y1={y(value)}
              y2={y(value)}
              className="stroke-line"
            />
            <text
              x={left - 8}
              y={y(value) + 3.5}
              textAnchor="end"
              className="fill-secondary text-[10px]"
            >
              {show(value)}
            </text>
          </g>
        ))}
        {[from, (from + to) / 2, to].map((at, i) => (
          <text
            key={at}
            x={x(at)}
            y={height - 6}
            textAnchor={(["start", "middle", "end"] as const)[i]}
            className="fill-secondary text-[10px]"
          >
            {clock(at)}
          </text>
        ))}
        {lines.map((line) =>
          line.length === 1 ? (
            <circle
              key={line[0]!.at}
              cx={x(line[0]!.at)}
              cy={y(line[0]!.value)}
              r={2}
              className="fill-accent"
            />
          ) : (
            <polyline
              key={line[0]!.at}
              points={line.map((p) => `${x(p.at)},${y(p.value)}`).join(" ")}
              fill="none"
              strokeWidth={2}
              strokeLinejoin="round"
              className="stroke-accent"
            />
          ),
        )}
        {hovered && (
          <g pointerEvents="none">
            <line
              x1={x(hovered.at)}
              x2={x(hovered.at)}
              y1={top}
              y2={height - bottom}
              className="stroke-secondary"
            />
            <circle
              cx={x(hovered.at)}
              cy={y(hovered.value)}
              r={4}
              strokeWidth={2}
              className="fill-accent stroke-panel"
            />
          </g>
        )}
      </svg>
    </figure>
  );
}
