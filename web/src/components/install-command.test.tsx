import { afterEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { InstallCommand } from "./install-command";

afterEach(cleanup);

const raw = "https://raw.githubusercontent.com/J2026-dev/auto_backup/main/build/install.sh";

describe("InstallCommand", () => {
  it("quotes shell arguments and joins a proxy prefix exactly once", () => {
    const { container } = render(<InstallCommand enrollToken="ek_'a$b" />);
    const command = () => container.querySelector("pre")!.textContent;
    expect(command()).toContain(`curl -fsSL '${raw}' | bash -s --`);
    expect(command()).toContain("--token 'ek_'\\''a$b'");
    fireEvent.click(screen.getByRole("radio", { name: /GitHub \+ 代理/ }));
    expect(screen.getByRole("button", { name: "复制安装指令" })).toBeDisabled();
    for (const suffix of ["", "/", "//"]) {
      fireEvent.change(screen.getByLabelText("GitHub 代理地址"), {
        target: { value: `https://proxy.test${suffix}` },
      });
      expect(command()).toContain(`'https://proxy.test/${raw}'`);
      expect(command()).toContain("--github-proxy 'https://proxy.test'");
    }
  });

  it("supports an unpublished binary and digest with the embedded installer", () => {
    const { container } = render(<InstallCommand enrollToken="ek_test" />);
    fireEvent.click(screen.getByRole("radio", { name: /Master 服务器/ }));
    fireEvent.change(screen.getByLabelText("Master 地址"), { target: { value: "https://master.test/" } });
    fireEvent.click(screen.getByText(/源码安装/));
    const binary = "https://master.test/download/agent-linux-arm64";
    fireEvent.change(screen.getByLabelText(/Agent 二进制地址/), { target: { value: binary } });
    const sha = screen.getByLabelText(/SHA-256/);
    fireEvent.change(sha, { target: { value: "abcd" } });
    expect(screen.getByRole("button", { name: "复制安装指令" })).toBeDisabled();
    fireEvent.change(sha, { target: { value: "a".repeat(64) } });
    const command = container.querySelector("pre")!.textContent;
    expect(command).toContain("'https://master.test/install.sh'");
    expect(command).toContain("--server 'https://master.test'");
    expect(command).toContain(`--agent-url '${binary}'`);
    expect(command).toContain(`--agent-sha256 '${"a".repeat(64)}'`);
    expect(command).not.toContain("github");
  });
});
