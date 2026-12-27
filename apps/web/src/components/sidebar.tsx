"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { sections } from "@/lib/sections";

const links = [
  { href: "/", title: "Overview" },
  ...sections.map(({ slug, title }) => ({ href: `/${slug}`, title })),
];

export function Sidebar() {
  const pathname = usePathname();
  return (
    <aside className="border-line bg-sidebar border-b p-3 md:w-56 md:shrink-0 md:border-r md:border-b-0">
      <p className="px-3 py-2 text-sm font-semibold">DBShift</p>
      <nav aria-label="Main">
        <ul className="flex gap-1 overflow-x-auto p-1 md:mt-3 md:flex-col">
          {links.map(({ href, title }) => {
            const active =
              pathname === href ||
              (href !== "/" && pathname.startsWith(`${href}/`));
            return (
              <li key={href}>
                <Link
                  href={href}
                  prefetch={false}
                  aria-current={active ? "page" : undefined}
                  className={`block rounded-md px-3 py-2 text-sm whitespace-nowrap ${
                    active
                      ? "bg-line text-primary"
                      : "text-secondary hover:text-primary"
                  }`}
                >
                  {title}
                </Link>
              </li>
            );
          })}
        </ul>
      </nav>
    </aside>
  );
}
