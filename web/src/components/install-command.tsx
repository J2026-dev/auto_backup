import { useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Copy, Check } from "lucide-react";
import { copyToClipboard } from "@/lib/utils";

type ScriptSource = "github" | "github-proxy" | "master";

interface InstallCommandProps {
  enrollToken: string;
}

const GITHUB_RAW_URL =
  "https://raw.githubusercontent.com/J2026-dev/auto_backup/main/build/install.sh";

function shellQuote(value: string) {
  return `'${value.replaceAll("'", "'\\''")}'`;
}

function isBaseURL(value: string) {
  try {
    const url = new URL(value);
    return ["http:", "https:"].includes(url.protocol) && !url.username && !url.password &&
      !url.search && !url.hash && !/\s/.test(value);
  } catch {
    return false;
  }
}

export function InstallCommand({ enrollToken }: InstallCommandProps) {
  const [scriptSource, setScriptSource] = useState<ScriptSource>("github");
  const [masterHost, setMasterHost] = useState(window.location.origin);
  const [githubProxy, setGithubProxy] = useState("");
  const [agentURL, setAgentURL] = useState("");
  const [agentSHA, setAgentSHA] = useState("");
  const [copied, setCopied] = useState(false);

  const server = masterHost.trim().replace(/\/+$/, "");
  const proxy = scriptSource === "github-proxy" ? githubProxy.trim().replace(/\/+$/, "") : "";
  const script = scriptSource === "master" ? `${server}/install.sh` : proxy ? `${proxy}/${GITHUB_RAW_URL}` : GITHUB_RAW_URL;
  const customURL = agentURL.trim();
  const checksum = agentSHA.trim();
  const valid = isBaseURL(server) && (scriptSource !== "github-proxy" || isBaseURL(proxy)) &&
    (!customURL || /^(https?:\/\/|file:\/\/\/)\S+$/.test(customURL)) &&
    (!checksum || /^[0-9a-f]{64}$/i.test(checksum));
  const command = [
    `curl -fsSL ${shellQuote(script)} | bash -s --`,
    `  --server ${shellQuote(server)}`,
    `  --token ${shellQuote(enrollToken)}`,
    ...(proxy ? [`  --github-proxy ${shellQuote(proxy)}`] : []),
    ...(customURL ? [`  --agent-url ${shellQuote(customURL)}`] : []),
    ...(checksum ? [`  --agent-sha256 ${shellQuote(checksum)}`] : []),
  ].join(" \\\n");

  const handleCopy = () => {
    copyToClipboard(command).then(() => {
      setCopied(true);
      setTimeout(() => setCopied(false), 2000);
    });
  };

  return (
    <div className="space-y-4">
      {/* Script source selection */}
      <div className="space-y-2">
        <Label>脚本来源</Label>
        <div className="space-y-2">
          {(
            [
              { value: "github", label: "GitHub（推荐）", desc: "直接从 GitHub 下载" },
              { value: "github-proxy", label: "GitHub + 代理", desc: "通过代理加速，适合国内网络" },
              { value: "master", label: "Master 服务器", desc: "从 Master 下载脚本" },
            ] as const
          ).map((option) => (
            <label
              key={option.value}
              className={`flex items-start gap-3 rounded-md border p-3 cursor-pointer transition-colors ${
                scriptSource === option.value
                  ? "border-primary bg-primary/5"
                  : "border-border hover:bg-muted/50"
              }`}
            >
              <input
                type="radio"
                name="script-source"
                value={option.value}
                checked={scriptSource === option.value}
                onChange={() => setScriptSource(option.value)}
                className="mt-0.5 accent-primary"
              />
              <div className="flex flex-col">
                <span className="text-sm font-medium">{option.label}</span>
                <span className="text-xs text-muted-foreground">{option.desc}</span>
              </div>
            </label>
          ))}
        </div>
      </div>

      {/* GitHub proxy input (only for github-proxy mode) */}
      {scriptSource === "github-proxy" && (
        <div className="space-y-2">
          <Label htmlFor="github-proxy">GitHub 代理地址</Label>
          <Input
            id="github-proxy"
            value={githubProxy}
            onChange={(e) => setGithubProxy(e.target.value)}
            placeholder="https://proxy.example.com/"
          />
        </div>
      )}

      {/* Master host input */}
      <div className="space-y-2">
        <Label htmlFor="master-host">Master 地址</Label>
        <Input
          id="master-host"
          value={masterHost}
          onChange={(e) => setMasterHost(e.target.value)}
          placeholder="http://master-ip:8080"
        />
        <p className="text-xs text-muted-foreground">
          Agent 将连接此地址与 Master 通信
        </p>
      </div>

      <details className="space-y-2">
        <summary className="cursor-pointer text-sm">源码安装 / 自定义 Agent 下载</summary>
        <Label htmlFor="agent-url">Agent 二进制地址（可选）</Label>
        <Input id="agent-url" value={agentURL} onChange={(e) => setAgentURL(e.target.value)}
          placeholder={`${server}/download/agent-linux-amd64`} />
        <Label htmlFor="agent-sha">SHA-256（建议填写）</Label>
        <Input id="agent-sha" value={agentSHA} onChange={(e) => setAgentSHA(e.target.value)} />
      </details>
      <p className="text-xs text-muted-foreground">
        脚本默认从 GitHub 最新正式版下载 Agent。首发前请选择 Master 服务器，并填写自建二进制地址。仅使用可信的下载源和代理。
      </p>

      {/* Generated install command */}
      <div className="space-y-2">
        <Label>安装指令</Label>
        <div className="relative">
          <pre className="bg-muted p-4 rounded-lg text-xs overflow-x-auto whitespace-pre-wrap break-all font-mono leading-relaxed">
            {valid ? command : "请检查 Master 地址、代理地址、Agent 地址和 SHA-256。"}
          </pre>
          <Button
            size="icon"
            variant="ghost"
            className="absolute top-2 right-2 h-8 w-8"
            onClick={handleCopy}
            disabled={!valid}
            aria-label="复制安装指令"
          >
            {copied ? <Check className="h-4 w-4 text-green-500" /> : <Copy className="h-4 w-4" />}
          </Button>
        </div>
      </div>
    </div>
  );
}
