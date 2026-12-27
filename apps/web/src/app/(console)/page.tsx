import Link from "next/link";
import { Status } from "@/components/status";
import { currentHealth } from "@/lib/current-health";

export default async function OverviewPage() {
  const { components, checkedAt } = await currentHealth();
  return (
    <>
      <h1 className="text-xl font-semibold">Overview</h1>

      <section aria-labelledby="services" className="mt-6">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <h2 id="services" className="text-sm font-medium">
            Services
          </h2>
          <p className="text-secondary text-xs">
            Checked at{" "}
            <time dateTime={checkedAt.toISOString()} className="font-mono">
              {checkedAt.toISOString().slice(11, 19)} UTC
            </time>
          </p>
        </div>
        <div className="border-line bg-panel mt-3 overflow-x-auto rounded-lg border">
          <table className="w-full text-left text-sm">
            <thead className="text-secondary text-xs">
              <tr>
                <th scope="col" className="px-4 py-3 font-medium">
                  Service
                </th>
                <th scope="col" className="px-4 py-3 font-medium">
                  Status
                </th>
                <th scope="col" className="px-4 py-3 font-medium">
                  Detail
                </th>
              </tr>
            </thead>
            <tbody>
              {components.map(({ name, state, detail }) => (
                <tr key={name} className="border-line border-t">
                  <th scope="row" className="px-4 py-3 font-normal">
                    {name}
                  </th>
                  <td className="px-4 py-3">
                    <Status state={state} />
                  </td>
                  <td className="text-secondary px-4 py-3">{detail}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      </section>

      <section aria-labelledby="migrations" className="mt-8">
        <h2 id="migrations" className="text-sm font-medium">
          Migrations
        </h2>
        <p className="border-line bg-panel text-secondary mt-3 rounded-lg border p-4 text-sm">
          You can{" "}
          <Link href="/migrations" className="underline">
            plan a migration, check it and replicate it
          </Link>
          , but not cut over yet. Lag and retained WAL are on the{" "}
          <Link href="/replication" className="underline">
            Replication
          </Link>{" "}
          page. Applications can already connect through the{" "}
          <Link href="/gateway" className="underline">
            Gateway
          </Link>
          .
        </p>
      </section>
    </>
  );
}
