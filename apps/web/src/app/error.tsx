"use client";

export default function ErrorPage({ reset }: { reset: () => void }) {
  return (
    <div role="alert">
      <h1 className="text-xl font-semibold">This page could not be loaded</h1>
      <button
        type="button"
        onClick={reset}
        className="border-line bg-panel mt-4 rounded-md border px-3 py-2 text-sm"
      >
        Try again
      </button>
    </div>
  );
}
