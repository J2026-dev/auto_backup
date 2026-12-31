import { describe, expect, it } from "vitest";
import { webdavOrigin, prepareStorage, REDACTED, WEBDAV_VENDORS } from "./storage-form";

const saved = {
  id: "dav", name: "Server", rclone_type: "webdav", created_at: "", updated_at: "",
  rclone_config: { url: "https://example.com/dav/", user: "name", pass: REDACTED },
};

describe("WebDAV configuration", () => {
  it.each([
    "", "https://", "https:///path", "ftp://a", "https:example.com", "//cloud/path", "https://:443/path",
    "https://name:p@example.com", "https://@example.com", "https://example.com/#part", "https://example.com/#",
    "https://example.com:0", "https://example.com:", "https://example.com:65536", "https://example.com/%ZZ",
    "https://example.com/?", "https://example.com/?token=abc", "https://example.com\\path",
  ])("rejects %s", url => {
    expect(webdavOrigin(url)).toBeUndefined();
    expect(() => prepareStorage("", "webdav", [["url", url]])).toThrow(/HTTP/);
  });

  it("defaults to other, accepts anonymous or token auth and preserves encoded path delimiters", () => {
    const url = "http://[::1]:8080/dav/users/@foo/%3F%23";
    expect(prepareStorage("", "webdav", [["url", ` ${url} `]]).rclone_config).toEqual({ url, vendor: "other" });
    expect(prepareStorage("", "webdav", [["url", url], ["bearer_token", "token"]]).rclone_config.bearer_token).toBe("token");
  });

  it("uses rclone vendor identifiers and validates the same fields in advanced mode", () => {
    expect(WEBDAV_VENDORS.map(v => v.value)).toEqual([
      "other", "nextcloud", "owncloud", "infinitescale", "fastmail", "sharepoint", "sharepoint-ntlm", "rclone",
    ]);
    const url = "https://example.com/dav";
    expect(() => prepareStorage("", "webdav", [["url", url], ["vendor", "alist"]])).toThrow(/vendor/);
    expect(() => prepareStorage("", "webdav", [["url", url], ["user", "me"]])).toThrow(/账号/);
    expect(() => prepareStorage("", "webdav", [["url", url], ["pass", "test"]])).toThrow(/账号/);
    expect(() => prepareStorage("", "webdav", [["url", url], ["URL", url]])).toThrow(/重复/);
    expect(() => prepareStorage("", "sftp", [["type", "webdav"]])).toThrow(/type/);
  });

  it("retains a saved secret only for the same key, type and origin", () => {
    const rows = (url: string) => Object.entries({ ...saved.rclone_config, url });
    expect(prepareStorage("", "webdav", rows("https://EXAMPLE.com/new"), saved).rclone_config.pass).toBe(REDACTED);
    for (const url of ["http://example.com", "https://example.com:443", "https://example.com:8443", "https://other.test"]) {
      expect(() => prepareStorage("", "webdav", rows(url), saved)).toThrow(/重新输入/);
    }
    expect(() => prepareStorage("", "sftp", [["pass", REDACTED]], saved)).toThrow(/重新输入/);
    expect(() => prepareStorage("", "sftp", [["pass", REDACTED]])).toThrow(/重新输入/);
    expect(() => prepareStorage("", "webdav", [...rows(saved.rclone_config.url), ["token", REDACTED]], saved)).toThrow(/重新输入/);
  });
});
