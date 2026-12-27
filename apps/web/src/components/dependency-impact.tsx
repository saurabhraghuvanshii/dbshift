import Link from "next/link";
import { load } from "@/lib/api";
import { impact } from "@/lib/dependencies";
import { formatTime } from "@/lib/format";
import type { Migration, ServerUse } from "@/lib/types";
import { Panel, Section } from "./ui";

const most = 8;
const listed = (names: string[]) =>
  names.length > most
    ? `${names.slice(0, most).join(", ")} and ${names.length - most} more`
    : names.join(", ");

/** What a cutover would mean for the applications of the source. */
export async function DependencyImpact({
  migration: { source_id, strategy, databases },
}: {
  migration: Migration;
}) {
  const result = await load<{ servers: ServerUse[] }>(
    `/v1/dependencies?connection_id=${encodeURIComponent(source_id)}`,
  );
  const use = result.state === "ok" ? result.data.servers[0] : undefined;
  // A physical migration moves the whole server.
  const found = use && impact(use, strategy === "physical" ? null : databases);
  const rows = found
    ? ([
        [
          "Connect directly",
          found.direct,
          "They stay on the old server unless you change their address.",
        ],
        [
          "Unclear",
          found.unclear,
          "DBShift cannot tell whether they use the gateway.",
        ],
        [
          "Use the gateway",
          found.follows,
          "They can follow it to the new server.",
        ],
        ["Undeclared", found.undeclared, "Find out whose they are."],
      ] as const)
    : [];
  return (
    <Section title="Applications of the source">
      <Panel>
        {!use?.coverage || !found ? (
          <p>Not known yet.</p>
        ) : (
          <>
            <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[12rem_1fr]">
              {rows.map(([name, names, meaning]) => (
                <div key={name} className="sm:contents">
                  <dt className="text-secondary">
                    {name} ({names.length})
                  </dt>
                  <dd className="break-words">
                    {names.length === 0 ? (
                      "None seen"
                    ) : (
                      <>
                        {listed(names)}
                        <span className="text-secondary block">{meaning}</span>
                      </>
                    )}
                  </dd>
                </div>
              ))}
            </dl>
            <p className="text-secondary mt-3 text-xs">
              Seen since {formatTime(use.coverage.since)}. Others may exist.{" "}
              <Link href={`/dependencies/${source_id}`} className="underline">
                See details and what was missed
              </Link>
            </p>
          </>
        )}
      </Panel>
    </Section>
  );
}
