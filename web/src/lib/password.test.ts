import { describe, expect, it } from "vitest";
import { validNewPassword } from "./password";

describe("new password byte limits", () => {
  it.each([
    ["a".repeat(11), false], ["a".repeat(12), true],
    ["测".repeat(4), true], ["测".repeat(24), true], ["测".repeat(24) + "x", false],
    ["🔒".repeat(18), true], ["🔒".repeat(19), false],
  ] as const)("checks UTF-8 bytes for %s", (password, expected) => {
    expect(validNewPassword(password)).toBe(expected);
  });
});
