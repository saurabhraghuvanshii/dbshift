import { expect, test } from "vitest";
import { formatBytes, formatTime } from "./format";

test("formatBytes", () => {
  expect(formatBytes(0)).toBe("0 B");
  expect(formatBytes(1023)).toBe("1023 B");
  expect(formatBytes(1536)).toBe("1.5 KiB");
  expect(formatBytes(1024 ** 6 * 2)).toBe("2048.0 PiB");
});

test("formatTime converts to UTC", () => {
  expect(formatTime("2026-12-25T14:43:10.5+05:30")).toBe(
    "2026-12-25 09:13 UTC",
  );
});
