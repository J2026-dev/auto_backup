import { afterEach, describe, expect, it } from "vitest";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { InstallCommand } from "./install-command";

afterEach(cleanup);

const raw = "https://raw.githubusercontent.com/J2026-dev/auto_backup/v0.1.1/build/install.sh";

describe("InstallCommand", () => {
  it("quotes shell arguments and never downloads the script through a proxy", () => {
    const { container } = render(<InstallCommand enrollToken="ek_'a$b" />);
    const command = () => container.querySelector("pre")!.textContent;
    expect(command()).toContain(`curl -fsSL --proto '=https' --proto-redir '=https' '${raw}' | bash -s --`);
    expect(command()).toContain("--token 'ek_'\\''a$b'");
    fireEvent.click(screen.getByRole("radio", { name: /GitHub \+ 代理/ }));
    expect(screen.getByRole("button", { name: "复制安装指令" })).toBeDisabled();
    fireEvent.change(screen.getByLabelText("GitHub 代理地址"), { target: { value: "http://proxy.test" } });
    expect(screen.getByRole("button", { name: "复制安装指令" })).toBeDisabled();
    for (const suffix of ["", "/", "//"]) {
      fireEvent.change(screen.getByLabelText("GitHub 代理地址"), {
        target: { value: `https://proxy.test${suffix}` },
      });
      expect(command().split("\n")[0]).toContain(`'${raw}'`);
      expect(command().split("\n")[0]).not.toContain("proxy.test");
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
    expect(screen.getByRole("button", { name: "复制安装指令" })).toBeDisabled();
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
    for (const value of ["", "http://host.test/agent", "file:///agent", "https://user:pass@host.test/agent"]) {
      fireEvent.change(screen.getByLabelText(/Agent 二进制地址/), { target: { value } });
      expect(screen.getByRole("button", { name: "复制安装指令" })).toBeDisabled();
    }
  });

  it("allows a local development server but requires HTTPS to download the installer", () => {
    render(<InstallCommand enrollToken="ek_test" />);
    const master = screen.getByLabelText("Master 地址");
    const copy = screen.getByRole("button", { name: "复制安装指令" });
    fireEvent.change(master, { target: { value: "http://remote.test" } });
    expect(copy).toBeDisabled();
    fireEvent.change(master, { target: { value: "http://localhost:8080" } });
    expect(copy).toBeEnabled();
    fireEvent.click(screen.getByRole("radio", { name: /Master 服务器/ }));
    expect(copy).toBeDisabled();
  });
});
