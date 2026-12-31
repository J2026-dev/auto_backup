import type { StorageConfig, StorageInput } from "@/types/storage";

export const WEBDAV_VENDORS = [
  { value: "other", label: "通用 WebDAV（含 AList）" },
  { value: "nextcloud", label: "Nextcloud" },
  { value: "owncloud", label: "ownCloud" },
  { value: "infinitescale", label: "ownCloud Infinite Scale" },
  { value: "fastmail", label: "Fastmail" },
  { value: "sharepoint", label: "SharePoint Online" },
  { value: "sharepoint-ntlm", label: "SharePoint（NTLM）" },
  { value: "rclone", label: "rclone serve webdav" },
];

interface Template {
  name: string;
  defaults: Record<string, string>;
  fields: { key: string; label: string; placeholder?: string }[];
}

export const STORAGE_TEMPLATES: Record<string, Template> = {
  webdav: {
    name: "WebDAV",
    defaults: { vendor: "other" },
    fields: [
      { key: "vendor", label: "服务商（vendor）" },
      { key: "url", label: "WebDAV URL", placeholder: "https://cloud.example.com/dav/" },
      { key: "user", label: "账号（用户名）" },
      { key: "pass", label: "应用密码或密码" },
    ],
  },
  s3: {
    name: "Amazon S3 / 兼容对象存储",
    defaults: { provider: "AWS", region: "us-east-1" },
    fields: [
      { key: "provider", label: "Provider (提供商)" },
      { key: "endpoint", label: "Endpoint (服务地址)" },
      { key: "bucket", label: "Bucket (存储桶)" },
      { key: "access_key_id", label: "Access Key ID (访问密钥)" },
      { key: "secret_access_key", label: "Secret Access Key (秘密密钥)" },
      { key: "region", label: "Region (区域)" },
    ],
  },
  sftp: {
    name: "SFTP",
    defaults: {},
    fields: [
      { key: "host", label: "主机地址" },
      { key: "user", label: "用户名" },
      { key: "pass", label: "密码" },
      { key: "port", label: "端口 (默认 22)" },
    ],
  },
  local: { name: "本地路径", defaults: {}, fields: [] },
};

export function webdavFirst(list: StorageConfig[] = []) {
  return [...list].sort((a, b) => Number(b.rclone_type === "webdav") - Number(a.rclone_type === "webdav"));
}

export const REDACTED = "[redacted]";

export function isSecret(key: string) {
  return /^(pass|headers)$|secret|token|password|access_key|api_key|private_key|key_pem|_key$/i.test(key);
}

// Match the API's scheme + host comparison, including an explicitly specified default port.
export function webdavOrigin(value: string) {
  const url = value.trim();
  const authority = /^https?:\/\/([^/?#]+)/i.exec(url);
  if (!authority || /[@%]/.test(authority[1]) || authority[1].endsWith(":") || /[\\?#\x00-\x1f\x7f]|%(?![0-9a-f]{2})/i.test(url)) return;
  try {
    const parsed = new URL(url);
    if (parsed.hostname && parsed.port !== "0") return authority[0].toLowerCase();
  } catch {
    return;
  }
}

export type ConfigRow = [string, string];

export function prepareStorage(name: string, type: string, rows: ConfigRow[], saved?: StorageConfig): StorageInput {
  if (!/^[a-z0-9][a-z0-9_-]*$/i.test(type)) throw new Error("请填写有效的 rclone 后端类型。");
  const keys = new Set<string>();
  for (const [key, value] of rows) {
    if (!/^[a-z0-9_]+$/i.test(key) || key.toLowerCase() === "type" || /[\r\n\0]/.test(value)) {
      throw new Error("高级参数名仅支持字母、数字和下划线，不能为 type，参数值不能换行。");
    }
    if (keys.has(key.toLowerCase())) throw new Error(`高级参数重复：${key}`);
    keys.add(key.toLowerCase());
  }
  const config = Object.fromEntries(rows);
  let canReuse = saved?.rclone_type === type;
  if (type === "webdav") {
    config.url = config.url?.trim() ?? "";
    const origin = webdavOrigin(config.url);
    if (!origin) throw new Error("请填写含主机名的 HTTP(S) WebDAV URL，不能包含账号、密码、查询参数（?）或片段（#）。");
    canReuse = canReuse && webdavOrigin(saved?.rclone_config.url ?? "") === origin;
    config.vendor = config.vendor?.trim().toLowerCase() || "other";
    if (!WEBDAV_VENDORS.some(({ value }) => value === config.vendor)) {
      throw new Error("不支持该 WebDAV vendor，请选择列表中的服务商或使用 other。");
    }
    if (config.user !== undefined) config.user = config.user.trim();
    if (!config.pass) delete config.pass;
    if (Boolean(config.user) !== Boolean(config.pass)) {
      throw new Error("请同时填写 WebDAV 账号和应用密码；匿名或令牌认证请将两项都留空。");
    }
  }
  for (const [key, value] of rows) {
    if (value === REDACTED && (!canReuse || saved?.rclone_config[key] !== REDACTED || !isSecret(key))) {
      throw new Error(`不能沿用原密钥（${key}）。新增配置、更换类型或服务器来源后，请重新输入密钥。`);
    }
  }
  return { name: name.trim(), rclone_type: type, rclone_config: config };
}
