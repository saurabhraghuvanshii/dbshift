import Link from "next/link";
import { redirect } from "next/navigation";
import type { ReactNode } from "react";
import { AutoRefresh } from "@/components/auto-refresh";
import { Sidebar } from "@/components/sidebar";
import { SignOut } from "@/components/sign-out";
import { Status } from "@/components/status";
import { PageHeader, Panel } from "@/components/ui";
import { currentUser, load } from "@/lib/api";
import { currentHealth } from "@/lib/current-health";
import { worstState } from "@/lib/health";
import { alertSummary } from "@/lib/servers";
import type { AlertRecord } from "@/lib/types";

export default async function ConsoleLayout({
  children,
}: {
  children: ReactNode;
}) {
  const [{ components }, user] = await Promise.all([
    currentHealth(),
    currentUser(),
  ]);
  if (user.state === "signed-out") redirect("/sign-in");
  const me = user.state === "ok" ? user.data : undefined;
  const alerts = me?.permissions.includes("connections:read")
    ? await load<{ alerts: AlertRecord[] }>("/v1/alerts")
    : undefined;
  const summary =
    alerts?.state === "ok" ? alertSummary(alerts.data.alerts) : "";

  return (
    <div className="flex min-h-screen flex-col md:flex-row">
      <a
        href="#main"
        className="bg-panel sr-only rounded-md px-3 py-2 focus:not-sr-only focus:absolute focus:top-2 focus:left-2"
      >
        Skip to content
      </a>
      <AutoRefresh />
      <Sidebar />
      <div className="min-w-0 flex-1">
        <header className="border-line text-secondary flex flex-wrap items-center justify-between gap-3 border-b px-6 py-3 text-sm">
          <span className="flex gap-3">
            Services
            <Status state={worstState(components)} />
            {summary && (
              <Link href="/replication" className="text-warn underline">
                ! {summary}
              </Link>
            )}
          </span>
          {me && (
            <span className="flex flex-wrap gap-3">
              <span className="text-primary break-all">{me.label}</span>
              <span>{me.role || "no role"}</span>
              <SignOut />
            </span>
          )}
        </header>
        <main id="main" tabIndex={-1} className="max-w-5xl p-6">
          {me && !me.role ? (
            <>
              <PageHeader title="You do not have access yet" />
              <Panel>
                <p>You are signed in, but nobody has given you a role.</p>
                <p className="text-secondary mt-2">
                  Ask a DBShift admin to assign one. They will find you by this
                  subject: <code className="break-all">{me.subject}</code>
                </p>
              </Panel>
            </>
          ) : (
            children
          )}
        </main>
      </div>
    </div>
  );
}
