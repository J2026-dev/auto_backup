import { describe, expect, it } from "vitest";
import { backupPaths, cleanRcloneArgs, defaultPolicyInput, defaultRcloneArgs, newRepoPath, submitRcloneArgs, validWebdavPath } from "./policies-page";

describe("policy rclone args helpers", () => {
  it("returns WebDAV transfer defaults", () => {
    expect(defaultRcloneArgs("webdav")).toEqual({
      transfers: "2",
      tpslimit: "4",
      retries: "10",
      "retries-sleep": "10s",
      "low-level-retries": "20",
      timeout: "10m0s",
    });
  });

  it("does not set defaults for non-WebDAV storage", () => {
    expect(defaultRcloneArgs("s3")).toEqual({});
    expect(defaultRcloneArgs("")).toEqual({});
  });

  it("trims rclone args and omits empty values", () => {
    expect(
      cleanRcloneArgs({
        transfers: " 2 ",
        tpslimit: "",
        retries: "   ",
        timeout: " 10m0s",
      }),
    ).toEqual({
      transfers: "2",
      timeout: "10m0s",
    });
  });

  it("returns undefined when no rclone args remain after cleaning", () => {
    expect(cleanRcloneArgs({ transfers: " ", timeout: "" })).toBeUndefined();
    expect(cleanRcloneArgs({})).toBeUndefined();
  });

  it("sends an empty object to clear saved args when editing", () => {
    expect(submitRcloneArgs({ transfers: " ", timeout: "" }, true)).toEqual({});
    expect(submitRcloneArgs({ transfers: " ", timeout: "" }, false)).toBeUndefined();
  });

  it("defaults policy task timeout to 6 hours", () => {
    expect(defaultPolicyInput().timeout_hours).toBe(6);
  });
});

describe("WebDAV repo paths", () => {
  it.each([".", "..", "x/../y", "./y", "/etc", "a\\b", "a//b", "https://cloud.test/path", "C:/data", "team/sub:dir", "team/line\nbreak", "team/\0dir"])("rejects %s", path => {
    expect(validWebdavPath(path)).toBe(false);
  });

  it("leaves a blank path for the server to generate", () => {
    expect(validWebdavPath("")).toBe(true);
    expect(newRepoPath("  ")).toBe("");
  });

  it.each([
    [" team/node.v1 ", "auto_backup/team/node.v1"],
    ["auto_backup/team/node", "auto_backup/team/node"],
    [" vaultfleet/team/node ", "vaultfleet/team/node"],
    ["vaultfleet-old/team", "auto_backup/vaultfleet-old/team"],
  ])("applies the default prefix once and preserves explicit legacy paths: %s", (input, expected) => {
    expect(validWebdavPath(input)).toBe(true);
    expect(newRepoPath(input)).toBe(expected);
    expect(newRepoPath(expected)).toBe(expected);
  });
});

it("ignores blank lines and repeated backup paths while retaining spaces within names", () => {
  expect(backupPaths([" /etc ", "", "  ", "/srv/my data", "/etc"])).toEqual(["/etc", "/srv/my data"]);
});
