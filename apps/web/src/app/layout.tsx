import { GeistMono } from "geist/font/mono";
import { GeistSans } from "geist/font/sans";
import type { Metadata } from "next";
import type { ReactNode } from "react";
import { AutoRefresh } from "@/components/auto-refresh";
import { Sidebar } from "@/components/sidebar";
import { Status } from "@/components/status";
import { currentHealth } from "@/lib/current-health";
import { worstState } from "@/lib/health";
import "./globals.css";

export const metadata: Metadata = {
  title: { default: "Overview · DBShift", template: "%s · DBShift" },
};

// Health must be checked when a page is viewed, never at build time.
export const dynamic = "force-dynamic";

export default async function RootLayout({
  children,
}: {
  children: ReactNode;
}) {
  const { components } = await currentHealth();
  return (
    <html
      lang="en"
      className={`${GeistSans.variable} ${GeistMono.variable} antialiased`}
    >
      <body className="flex min-h-screen flex-col md:flex-row">
        <a
          href="#main"
          className="bg-panel sr-only rounded-md px-3 py-2 focus:not-sr-only focus:absolute focus:top-2 focus:left-2"
        >
          Skip to content
        </a>
        <AutoRefresh />
        <Sidebar />
        <div className="min-w-0 flex-1">
          <header className="border-line flex items-center justify-between border-b px-6 py-3 text-sm">
            <span className="text-secondary">Local lab</span>
            <span className="flex gap-3">
              <span className="text-secondary">Services</span>
              <Status state={worstState(components)} />
            </span>
          </header>
          <main id="main" tabIndex={-1} className="max-w-5xl p-6">
            {children}
          </main>
        </div>
      </body>
    </html>
  );
}
