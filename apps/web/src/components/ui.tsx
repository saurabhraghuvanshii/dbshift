import type { ComponentProps, ReactNode } from "react";

export const buttonStyle =
  "border-line bg-panel hover:bg-line inline-block rounded-md border px-3 py-2 text-sm disabled:opacity-50";
export const primaryButtonStyle =
  "bg-accent text-background hover:bg-primary inline-block rounded-md px-3 py-2 text-sm font-medium disabled:opacity-50";
export const inputStyle =
  "border-line bg-background w-full rounded-md border px-3 py-2 text-sm";

export function PageHeader({
  title,
  children,
}: {
  title: string;
  children?: ReactNode;
}) {
  return (
    <div className="flex min-h-10 flex-wrap items-center justify-between gap-3">
      <h1 className="text-xl font-semibold break-words">{title}</h1>
      {children && <div className="flex flex-wrap gap-2">{children}</div>}
    </div>
  );
}

export function Panel({ children }: { children: ReactNode }) {
  return (
    <div className="border-line bg-panel mt-3 rounded-lg border p-4 text-sm">
      {children}
    </div>
  );
}

export function Section({
  title,
  children,
}: {
  title: string;
  children: ReactNode;
}) {
  return (
    <section className="mt-8">
      <h2 className="text-sm font-medium">{title}</h2>
      {children}
    </section>
  );
}

export function Table({
  label,
  columns,
  children,
}: {
  label: string;
  columns: readonly string[];
  children: ReactNode;
}) {
  return (
    <div className="border-line bg-panel mt-3 overflow-x-auto rounded-lg border">
      <table aria-label={label} className="w-full text-left text-sm">
        <thead className="text-secondary text-xs">
          <tr>
            {columns.map((column) => (
              <th key={column} scope="col" className="px-4 py-3 font-medium">
                {column}
              </th>
            ))}
          </tr>
        </thead>
        <tbody className="[&>tr]:border-line [&>tr]:border-t">{children}</tbody>
      </table>
    </div>
  );
}

export function RowHeader({ children }: { children: ReactNode }) {
  return (
    <th scope="row" className="px-4 py-3 font-normal">
      {children}
    </th>
  );
}

export function Cell({ children }: { children?: ReactNode }) {
  return <td className="text-secondary px-4 py-3">{children}</td>;
}

export function Field({
  label,
  hint,
  children,
}: {
  label: string;
  hint?: string;
  children: ReactNode;
}) {
  return (
    <label className="block text-sm">
      <span className="mb-1 block">{label}</span>
      {children}
      {hint && (
        <span className="text-secondary mt-1 block text-xs">{hint}</span>
      )}
    </label>
  );
}

export function Input(props: ComponentProps<"input">) {
  return <input {...props} className={inputStyle} />;
}

export function ErrorMessage({ children }: { children?: ReactNode }) {
  return (
    <div role="alert" className="text-bad text-sm">
      {children}
    </div>
  );
}

/** Shown in place of page data that could not be loaded. */
export function NotLoaded({ state }: { state: "forbidden" | "unavailable" }) {
  return (
    <Panel>
      {state === "forbidden"
        ? "Your role does not allow you to see this. Ask an admin for access."
        : "The control plane is not responding, so this page has no data to show."}
    </Panel>
  );
}
