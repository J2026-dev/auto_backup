import { useEffect, useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { listPolicies, createPolicy, updatePolicy, deletePolicy } from "@/services/policies";
import { listAgents, backupNow } from "@/services/agents";
import { listStorage } from "@/services/storage";
import { ApiError } from "@/services/http";
import { webdavFirst } from "../storage/storage-form";

import { BackupPolicy, PolicyInput, RetentionConfig } from "@/types/policy";
import { StatusBadge } from "@/components/status-badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Plus, Settings2, Trash2, MoreHorizontal, Play, ChevronDown } from "lucide-react";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Sheet, SheetTrigger } from "@/components/ui/sheet";
import { SettingsForm, SettingsGroup } from "../storage/settings-form";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Textarea } from "@/components/ui/textarea";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { DirectoryBrowser } from "@/components/directory-browser";

import { format } from "date-fns";
import { zhCN } from "date-fns/locale";
import { toast } from "sonner";
import { describeCron } from "@/lib/cron";
import { policyText } from "./policy-i18n";

const RETENTION_PRESETS = {
  basic: {
    label: "基础",
    description: "约 3 个月深度，适合非关键数据",
    values: { keep_last: 7, keep_daily: 7, keep_weekly: 4, keep_monthly: 3 },
  },
  standard: {
    label: "标准",
    description: "约半年深度，适合大多数场景",
    values: { keep_last: 10, keep_daily: 7, keep_weekly: 4, keep_monthly: 6 },
  },
  archive: {
    label: "长期归档",
    description: "约 1 年深度，适合重要业务数据",
    values: { keep_last: 10, keep_daily: 14, keep_weekly: 8, keep_monthly: 12 },
  },
  custom: {
    label: "自定义",
    description: "手动设置各维度保留数量",
    values: { keep_last: 7, keep_daily: 7, keep_weekly: 4, keep_monthly: 6 },
  },
} as const;

const MAX_RETENTION_COUNT = 2_147_483_647;
const RETENTION_FIELDS = [
  ["keep_last", "保留最近副本", "始终保留最近 N 个快照"],
  ["keep_daily", "保留每日副本", "每天保留 1 个，共 N 天"],
  ["keep_weekly", "保留每周副本", "每周保留 1 个，共 N 周"],
  ["keep_monthly", "保留每月副本", "每月保留 1 个，共 N 个月"],
] as const;

const RCLONE_ARG_FIELDS = [
  {
    key: "transfers",
    label: "并发传输数",
    description: "同时上传的文件数",
    defaultValue: "4",
    webdavValue: "2",
  },
  {
    key: "tpslimit",
    label: "每秒请求数",
    description: "限制每秒 HTTP 请求数，0 = 不限",
    defaultValue: "0",
    webdavValue: "4",
  },
  {
    key: "retries",
    label: "重试次数",
    description: "失败后重试次数",
    defaultValue: "3",
    webdavValue: "10",
  },
  {
    key: "retries-sleep",
    label: "重试间隔",
    description: "重试之间的等待时间（如 10s）",
    defaultValue: "0",
    webdavValue: "10s",
  },
  {
    key: "low-level-retries",
    label: "底层重试",
    description: "底层 IO 错误重试次数",
    defaultValue: "10",
    webdavValue: "20",
  },
  {
    key: "timeout",
    label: "请求超时",
    description: "单次 HTTP 请求超时（如 5m0s）",
    defaultValue: "5m0s",
    webdavValue: "10m0s",
  },
] as const;

export function defaultPolicyInput(): PolicyInput {
  return {
    agent_id: "",
    storage_id: "",
    repo_path: "",
    restic_password: "",
    backup_dirs: [],
    exclude_patterns: ["/tmp", "/proc", "/sys", "/dev"],
    schedule: "0 2 * * *",
    retention: {
      keep_last: 10,
      keep_daily: 7,
      keep_weekly: 4,
      keep_monthly: 6,
    },
    rclone_args: {},
    timeout_hours: 6,
  };
}

export function defaultRcloneArgs(storageType: string): Record<string, string> {
  if (storageType.toLowerCase() !== "webdav") {
    return {};
  }
  return Object.fromEntries(RCLONE_ARG_FIELDS.map((field) => [field.key, field.webdavValue]));
}

export function cleanRcloneArgs(args?: Record<string, string>): Record<string, string> | undefined {
  const cleaned = Object.fromEntries(
    Object.entries(args ?? {})
      .map(([key, value]) => [key, value.trim()] as const)
      .filter(([, value]) => value.length > 0),
  );
  return Object.keys(cleaned).length > 0 ? cleaned : undefined;
}

export function submitRcloneArgs(args: Record<string, string> | undefined, clearWhenEmpty: boolean): Record<string, string> | undefined {
  const cleaned = cleanRcloneArgs(args);
  if (cleaned || !clearWhenEmpty) {
    return cleaned;
  }
  return {};
}

const REPO_PREFIX = "auto_backup/";

export function newRepoPath(input: string) {
  const path = input.trim();
  // An empty path asks the server to generate its per-node default.
  if (!path || path.startsWith(REPO_PREFIX) || path.startsWith("vaultfleet/")) return path;
  return REPO_PREFIX + path;
}

export function validWebdavPath(input: string) {
  const path = input.trim();
  if (!path) return true;
  return !/[\\:\0\r\n]/.test(path) &&
    path.split("/").every(part => part !== "" && part !== "." && part !== "..");
}

// Preserve empty lines while typing; only normalize the paths used by the picker and API.
export function backupPaths(lines: string[]) {
  return [...new Set(lines.map(line => line.trim()).filter(Boolean))];
}

function detectRetentionPreset(retention: RetentionConfig): string {
  for (const [key, preset] of Object.entries(RETENTION_PRESETS)) {
    if (key === "custom") continue;
    const v = preset.values;
    if ((retention.keep_last ?? 0) === v.keep_last && (retention.keep_daily ?? 0) === v.keep_daily && (retention.keep_weekly ?? 0) === v.keep_weekly && (retention.keep_monthly ?? 0) === v.keep_monthly) {
      return key;
    }
  }
  return "custom";
}

export function PoliciesPage() {
  const queryClient = useQueryClient();
  const { t, scheduleSummary } = policyText(document.documentElement.lang);
  const [isDrawerOpen, setIsDrawerOpen] = useState(false);
  const [editingId, setEditingId] = useState<string | null>(null);
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);
  const [confirmBackupAgentId, setConfirmBackupAgentId] = useState<string | null>(null);
  const [retentionPreset, setRetentionPreset] = useState("standard");
  const [transferExpanded, setTransferExpanded] = useState<boolean>();

  const [formData, setFormData] = useState<PolicyInput>(() => defaultPolicyInput());

  const policyQuery = useQuery({ queryKey: ["policies"], queryFn: () => listPolicies() });
  const agentQuery = useQuery({ queryKey: ["agents"], queryFn: listAgents });
  const storageQuery = useQuery({ queryKey: ["storage"], queryFn: listStorage });
  const { data: policies, isLoading } = policyQuery;
  const { data: agents } = agentQuery;
  const policyByAgent = new Map(policies?.map(policy => [policy.agent_id, policy] as const));
  const agentById = new Map(agents?.map(agent => [agent.id, agent] as const));
  const agentName = (id: string) => agentById.get(id)?.name || id;
  const selectedAgent = agentById.get(formData.agent_id);
  const storages = webdavFirst(storageQuery.data);
  const preferredId = storages.find(s => s.rclone_type === "webdav")?.id;
  useEffect(() => {
    if (isDrawerOpen && !editingId && preferredId) {
      setFormData(current => current.storage_id ? current : { ...current, storage_id: preferredId });
    }
  }, [isDrawerOpen, editingId, preferredId]);

  const selectedStorage = storages.find(s => s.id === formData.storage_id);
  const isWebdav = selectedStorage?.rclone_type === "webdav";
  // Keep explicit edits (including cleared fields) separate from type-specific defaults.
  const transferArgs = {
    ...(editingId ? {} : defaultRcloneArgs(selectedStorage?.rclone_type ?? "")),
    ...formData.rclone_args,
  };
  const advancedTransferOpen = transferExpanded ?? ((!editingId && isWebdav) || !!cleanRcloneArgs(formData.rclone_args));
  const invalidPath = !editingId && isWebdav && !validWebdavPath(formData.repo_path);

  const resetPolicyFormState = () => {
    setEditingId(null);
    setFormData(defaultPolicyInput());
    setRetentionPreset("standard");
    setTransferExpanded(undefined);
  };

  const createMutation = useMutation({
    mutationFn: createPolicy,
    onSuccess: () => {
      resetPolicyFormState();
      setIsDrawerOpen(false);
      queryClient.invalidateQueries({ queryKey: ["policies"] });
      toast.success(t("策略已创建"));
    },
    onError: (error) => {
      if (error instanceof ApiError && error.status === 409) {
        // A policy may have been created elsewhere while the drawer was open.
        queryClient.invalidateQueries({ queryKey: ["policies"] });
        return;
      }
      toast.error(t("创建策略失败"), { description: error.message });
    },
  });

  const updateMutation = useMutation({
    mutationFn: (data: Partial<PolicyInput>) => updatePolicy(editingId!, data),
    onSuccess: () => {
      resetPolicyFormState();
      setIsDrawerOpen(false);
      queryClient.invalidateQueries({ queryKey: ["policies"] });
      toast.success(t("策略已更新"));
    },
    onError: (error: any) => {
      toast.error(t("更新策略失败"), { description: error.message });
    },
  });

  const deleteMutation = useMutation({
    mutationFn: deletePolicy,
    onSuccess: () => {
      setConfirmDeleteId(null);
      queryClient.invalidateQueries({ queryKey: ["policies"] });
      toast.success("策略已删除");
    },
    onError: (error: any) => {
      toast.error("删除策略失败", { description: error.message });
    },
  });

  const backupMutation = useMutation({
    mutationFn: (agentId: string) => backupNow(agentId),
    onSuccess: (data) => {
      setConfirmBackupAgentId(null);
      const agent = agents?.find(a => a.id === confirmBackupAgentId);
      if (agent?.status === "online") {
        toast.success("备份命令已下发", { description: `Message ID: ${data.message_id}` });
      } else {
        toast.info("备份命令已排队", { description: "节点上线后将自动执行" });
      }
      queryClient.invalidateQueries({ queryKey: ["tasks"] });
    },
    onError: (error: any) => {
      toast.error("发起备份失败", { description: error.message });
    },
  });

  const handleEdit = (policy: BackupPolicy) => {
    createMutation.reset();
    updateMutation.reset();
    setEditingId(policy.id);
    setFormData({
      agent_id: policy.agent_id,
      storage_id: policy.storage_id,
      repo_path: policy.repo_path,
      backup_dirs: policy.backup_dirs,
      exclude_patterns: policy.exclude_patterns,
      schedule: policy.schedule,
      retention: policy.retention,
      rclone_args: policy.rclone_args || {},
      timeout_hours: policy.timeout_hours || 6,
    });
    setRetentionPreset(detectRetentionPreset(policy.retention));
    setTransferExpanded(undefined);
    setIsDrawerOpen(true);
  };

  const saving = createMutation.isPending || updateMutation.isPending;
  const handleDrawerClose = (open: boolean) => {
    if (saving) return;
    setIsDrawerOpen(open);
    if (!open) {
      resetPolicyFormState();
      createMutation.reset();
      updateMutation.reset();
    }
  };

  const conflictId = createMutation.error instanceof ApiError && createMutation.error.status === 409
    ? createMutation.variables?.agent_id : undefined;
  const occupied = (agentId: string) => policyByAgent.has(agentId) || agentId === conflictId;
  const selectedPolicy = policyByAgent.get(formData.agent_id);
  const duplicate = !editingId && occupied(formData.agent_id);
  const editTarget = duplicate ? selectedPolicy : policies?.length === 1 ? policies[0] : undefined;
  const hasAvailableAgent = agents?.some(agent => !occupied(agent.id));
  const loadFailed = policyQuery.isError || agentQuery.isError || storageQuery.isError;
  const loading = policyQuery.isPending || policyQuery.isFetching || agentQuery.isPending || storageQuery.isPending;
  const paths = backupPaths(formData.backup_dirs);
  const invalidDirs = paths.some(path => !path.startsWith("/") || /[\0\r\n]/.test(path));
  const password = formData.restic_password ?? "";
  const invalidPassword = !editingId && password !== "" && (!password.trim() || /[\0\r\n]/.test(password));
  const timeout = formData.timeout_hours ?? 6;
  const schedule = formData.schedule.trim();
  const counts = RETENTION_FIELDS.map(([key]) => formData.retention[key] ?? 0);
  const invalidRetention = !counts.some(count => count > 0) ||
    counts.some(count => !Number.isInteger(count) || count < 0 || count > MAX_RETENTION_COUNT);
  const setupHint = editingId ? undefined
    : loadFailed ? t("无法加载策略、节点或存储，请重试。")
    : loading ? t("正在加载…")
    : !agents?.length ? t("请先添加节点，再创建策略。")
    : !hasAvailableAgent ? t("所有节点均已有策略，请编辑已有策略。")
    : !storages.length ? t("请先配置存储，再创建策略。")
    : undefined;
  const validationError = duplicate ? t("该节点已有策略，请编辑已有策略或选择其他节点。")
    : invalidPath ? t("请填写相对子目录，不要包含前导 /、反斜杠、冒号、空目录段、. 或 ..。")
    : invalidPassword ? t("密码不能只含空白或包含换行、空字符。")
    : invalidDirs ? t("备份目录必须是以 / 开头的绝对路径。")
    : !Number.isInteger(timeout) || timeout < 1 || timeout > 72 ? t("任务超时应为 1 至 72 之间的整数。")
    : invalidRetention ? t("保留数量须为非负整数，且至少保留一个快照。")
    : undefined;
  const requiredHint = !editingId && !selectedAgent ? t("请选择节点")
    : !editingId && !selectedStorage ? t("请选择存储")
    : !paths.length ? t("请至少填写一个备份目录。")
    : !schedule ? t("请填写 Cron 调度。")
    : undefined;
  const blocked = saving || !!(setupHint || validationError || requiredHint);
  const saveError = editingId ? updateMutation.error
    : !conflictId && createMutation.variables?.agent_id === formData.agent_id ? createMutation.error : null;

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    if (blocked) return;
    const { repo_path, restic_password, agent_id, ...fields } = formData;
    const submitData = {
      ...fields,
      backup_dirs: paths,
      schedule,
      rclone_args: submitRcloneArgs(transferArgs, !!editingId || isWebdav),
      timeout_hours: timeout,
    };
    if (editingId) {
      updateMutation.mutate(submitData);
    } else {
      createMutation.mutate({ ...submitData, agent_id, restic_password, repo_path: newRepoPath(repo_path) });
    }
  };

  return (
    <div className="min-w-0 space-y-4 sm:space-y-5">
      <div className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">备份策略</h1>
        <Sheet open={isDrawerOpen} onOpenChange={handleDrawerClose}>
          <SheetTrigger asChild>
            <Button className="rounded-full px-5">
              <Plus className="h-4 w-4" /> {t("添加策略")}
            </Button>
          </SheetTrigger>
          <SettingsForm
            title={editingId ? t("编辑策略") : t("添加新策略")}
            description={editingId ? t("节点、存储和仓库路径不可修改。") : t("选择备份目录、目标仓库与自动备份时间。")}
            label={t("备份策略表单")}
            onSubmit={handleSubmit}
            disabled={saving}
            error={validationError || saveError?.message}
            actions={
              <>
                {!validationError && !saveError && (setupHint || requiredHint) && (
                  <p role="status" className="text-sm text-muted-foreground">{setupHint || requiredHint}</p>
                )}
                <Button type="submit" className="h-11 w-full rounded-full" disabled={blocked}>
                  {saving ? t("正在提交…") : t("提交策略")}
                </Button>
              </>
            }
          >
            <SettingsGroup title={t("备份位置")}>
              <div className="grid min-w-0 gap-4 sm:grid-cols-2">
                <div className="min-w-0 space-y-2">
                  <Label htmlFor="agent_id">{t("选择节点")}</Label>
                  <Select
                    value={formData.agent_id}
                    onValueChange={(agent_id) => {
                      if (!editingId && !occupied(agent_id)) setFormData({ ...formData, agent_id });
                    }}
                    disabled={!!editingId || saving || loading || loadFailed || !hasAvailableAgent}
                  >
                    <SelectTrigger
                      id="agent_id"
                      aria-required={!editingId}
                      aria-describedby={editingId ? undefined : "policy-agent-hint"}
                      aria-invalid={duplicate}
                    >
                      <SelectValue placeholder={t("请选择节点")}>
                        {formData.agent_id ? agentName(formData.agent_id) : undefined}
                      </SelectValue>
                    </SelectTrigger>
                    <SelectContent>
                      {agents?.map(agent => {
                        const taken = !editingId && occupied(agent.id);
                        return (
                          <SelectItem key={agent.id} value={agent.id} disabled={taken}>
                            {agent.name || agent.id}{taken && ` · ${t("已有策略")}`}
                          </SelectItem>
                        );
                      })}
                    </SelectContent>
                  </Select>
                </div>
                <div className="min-w-0 space-y-2">
                  <Label htmlFor="storage_id">{t("选择存储")}</Label>
                  <Select
                    value={formData.storage_id}
                    onValueChange={(storage_id) => {
                      setFormData({ ...formData, storage_id });
                      setTransferExpanded(undefined);
                    }}
                    disabled={!!editingId || saving || !storages.length}
                  >
                    <SelectTrigger id="storage_id" aria-required={!editingId}>
                      <SelectValue placeholder={t("请选择存储")}>
                        {editingId && !selectedStorage ? formData.storage_id : undefined}
                      </SelectValue>
                    </SelectTrigger>
                    <SelectContent>
                      {storages.map(s => <SelectItem key={s.id} value={s.id}>{s.name}{s.rclone_type === "webdav" && " · WebDAV"}</SelectItem>)}
                    </SelectContent>
                  </Select>
                </div>
              </div>

              {!editingId && (
                <div className="flex flex-wrap items-center gap-2 rounded-2xl bg-muted/60 p-3">
                  <p id="policy-agent-hint" className="min-w-36 flex-1 text-xs leading-relaxed text-muted-foreground">
                    {t("每个节点只能有一条备份策略。已有策略的节点请直接编辑。")}
                  </p>
                  {(loadFailed || (duplicate && !selectedPolicy && !loading)) && (
                    <Button type="button" size="sm" variant="secondary" onClick={() => {
                      policyQuery.refetch();
                      if (agentQuery.isError) agentQuery.refetch();
                      if (storageQuery.isError) storageQuery.refetch();
                    }}>
                      {t("重新加载")}
                    </Button>
                  )}
                  {editTarget ? (
                    <Button type="button" size="sm" variant="secondary" className="max-w-full" onClick={() => handleEdit(editTarget)}>
                      <Settings2 /> <span className="truncate">{t("编辑已有策略")} · {agentName(editTarget.agent_id)}</span>
                    </Button>
                  ) : !duplicate && policies && policies.length > 1 && (
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button type="button" size="sm" variant="secondary">{t("编辑已有策略")} <ChevronDown /></Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        {policies.map(policy => (
                          <DropdownMenuItem key={policy.id} onSelect={() => handleEdit(policy)}>
                            <span className="min-w-0 wrap-anywhere">
                              {agentName(policy.agent_id)}
                              <span className="block text-xs text-muted-foreground">{policy.repo_path}</span>
                            </span>
                          </DropdownMenuItem>
                        ))}
                      </DropdownMenuContent>
                    </DropdownMenu>
                  )}
                </div>
              )}

              <div className="space-y-2">
                <Label htmlFor="repo_path">{t("仓库子路径")}</Label>
                <Input
                  id="repo_path"
                  value={formData.repo_path}
                  onChange={(e) => setFormData({ ...formData, repo_path: e.target.value })}
                  placeholder={t("留空自动生成，如需指定可填 team/node-1")}
                  disabled={!!editingId}
                  aria-invalid={invalidPath}
                  aria-describedby="repo-path-hint"
                />
                <p id="repo-path-hint" className="text-xs text-muted-foreground break-all">
                  {editingId ? t("已保存的仓库路径不可修改。") : (
                    <>
                      {isWebdav && t("相对于 WebDAV 目录，不要填写完整 URL。")}{" "}
                      {formData.repo_path.trim()
                        ? `${t("仓库路径：")}${newRepoPath(formData.repo_path)}`
                        : `${t("留空由服务器自动生成：")}${REPO_PREFIX}${formData.agent_id || t("节点 ID")}`}
                    </>
                  )}
                </p>
              </div>

              {!editingId && (
                <div className="space-y-2">
                  <Label htmlFor="restic_password">{t("Restic 仓库密码（可选）")}</Label>
                  <Input
                    id="restic_password"
                    type="password"
                    autoComplete="new-password"
                    value={password}
                    onChange={(e) => setFormData({ ...formData, restic_password: e.target.value })}
                    placeholder={t("与存储登录密码不同")}
                    aria-describedby="restic-password-hint"
                    aria-invalid={invalidPassword}
                  />
                  <p id="restic-password-hint" className="text-xs leading-relaxed text-muted-foreground">
                    {t("留空将使用 Restic 无密码模式。能读取仓库的人无需密码即可恢复数据。")}
                  </p>
                </div>
              )}
            </SettingsGroup>
            <SettingsGroup>
              <div className="space-y-3">
                <Label htmlFor="backup_dirs" className="text-base font-semibold">{t("备份目录")}</Label>
                <Textarea
                  id="backup_dirs"
                  value={formData.backup_dirs.join("\n")}
                  onChange={(e) => setFormData({ ...formData, backup_dirs: e.target.value.split("\n") })}
                  placeholder={t("每行一个绝对路径，例如 /etc")}
                  aria-invalid={invalidDirs}
                  aria-required="true"
                  rows={3}
                />
                {selectedAgent && !duplicate && (
                  selectedAgent.status === "online" ? (
                    <DirectoryBrowser
                      key={selectedAgent.id}
                      agentId={selectedAgent.id}
                      selectedPaths={paths}
                      onSelect={(path) => {
                        if (!paths.includes(path)) setFormData({ ...formData, backup_dirs: [...paths, path] });
                      }}
                      onDeselect={(path) => setFormData({ ...formData, backup_dirs: paths.filter(d => d !== path) })}
                    />
                  ) : (
                    <p className="text-xs text-muted-foreground">{t("节点离线，无法使用文件浏览器。请手动输入路径。")}</p>
                  )
                )}
              </div>
            </SettingsGroup>
            <SettingsGroup title={t("任务调度")}>
              <div className="space-y-2">
                <Label htmlFor="schedule">{t("Cron 调度")}</Label>
                <Input
                  id="schedule"
                  aria-required="true"
                  value={formData.schedule}
                  onChange={(e) => setFormData({ ...formData, schedule: e.target.value })}
                  placeholder="0 2 * * *"
                />
                <p className="text-xs text-muted-foreground">
                  {schedule && `${scheduleSummary(schedule)} — `}{t("标准 Cron 表达式（分 时 日 月 周）。")}
                </p>
              </div>

              <div className="space-y-2">
                <Label htmlFor="timeout_hours">{t("任务超时（小时）")}</Label>
                <Input
                  id="timeout_hours"
                  type="number"
                  min={1}
                  max={72}
                  value={formData.timeout_hours ?? ""}
                  onChange={(e) => {
                    const value = e.target.value;
                    setFormData({ ...formData, timeout_hours: value === "" ? undefined : Number(value) });
                  }}
                  placeholder="6"
                />
                <p className="text-xs text-muted-foreground">{t("备份任务超过此时间未完成将自动标记为超时，默认 6 小时")}</p>
              </div>
            </SettingsGroup>
            <SettingsGroup title={t("保留策略")}>
              <p className="text-xs text-muted-foreground">{t("每次备份后自动清理旧快照，释放存储空间。")}</p>
              <div className="grid grid-cols-2 gap-2">
                {Object.entries(RETENTION_PRESETS).map(([key, preset]) => (
                  <button
                    key={key}
                    type="button"
                    onClick={() => {
                      setRetentionPreset(key);
                      if (key !== "custom") {
                        setFormData({ ...formData, retention: { ...preset.values } });
                      }
                    }}
                    aria-pressed={retentionPreset === key}
                    className={`rounded-2xl p-3 text-left transition-colors ${
                      retentionPreset === key
                        ? "bg-secondary text-secondary-foreground"
                        : "bg-muted/60 hover:bg-muted"
                    }`}
                  >
                    <div className="text-sm font-medium">{t(preset.label)}</div>
                    <div className="text-[11px] text-muted-foreground mt-0.5">{t(preset.description)}</div>
                  </button>
                ))}
              </div>
              {retentionPreset === "custom" && (
                <div className="grid grid-cols-2 gap-4 pt-2">
                  {RETENTION_FIELDS.map(([key, label, hint]) => (
                    <div key={key} className="space-y-1.5">
                      <Label htmlFor={key} className="text-xs">{t(label)}</Label>
                      <Input
                        id={key}
                        type="number"
                        min={0}
                        max={MAX_RETENTION_COUNT}
                        value={formData.retention[key] ?? ""}
                        placeholder="0"
                        aria-describedby={`${key}-hint`}
                        onChange={(e) => setFormData({
                          ...formData,
                          retention: { ...formData.retention, [key]: e.target.value === "" ? undefined : Number(e.target.value) },
                        })}
                      />
                      <p id={`${key}-hint`} className="text-[11px] text-muted-foreground">{t(hint)}</p>
                    </div>
                  ))}
                </div>
              )}
              {retentionPreset !== "custom" && (
                <div className="text-xs leading-relaxed text-muted-foreground">
                  {t("最近")} {formData.retention.keep_last ?? 0} · {t("每日")} {formData.retention.keep_daily ?? 0} · {t("每周")} {formData.retention.keep_weekly ?? 0} · {t("每月")} {formData.retention.keep_monthly ?? 0}
                </div>
              )}
            </SettingsGroup>
            <SettingsGroup>
              <button
                type="button"
                className="flex w-full items-center justify-between text-left"
                onClick={() => setTransferExpanded(!advancedTransferOpen)}
                aria-expanded={advancedTransferOpen}
                aria-controls="advanced-transfer-params"
              >
                <span className="flex items-center gap-2">
                  <Settings2 className="h-4 w-4 text-primary" />
                  <span className="text-base font-semibold">{t("高级传输参数")}</span>
                </span>
                <ChevronDown
                  className={`h-4 w-4 text-muted-foreground transition-transform ${advancedTransferOpen ? "rotate-180" : ""}`}
                />
              </button>

              {advancedTransferOpen && (
                <div id="advanced-transfer-params" className="grid grid-cols-1 gap-4 pt-1 sm:grid-cols-2">
                  <div className="sm:col-span-2 text-xs text-muted-foreground space-y-2">
                    <p className="leading-relaxed">{t("留空使用 rclone 自身默认值。")}{" "}{!editingId && t("切换存储仅替换推荐值，保留手动修改的参数。")}</p>
                    <div className="flex flex-wrap gap-2">
                      {isWebdav && (
                        <Button type="button" size="sm" variant="secondary"
                          className="rounded-full"
                          onClick={() => setFormData({ ...formData, rclone_args: editingId ? defaultRcloneArgs("webdav") : {} })}
                        >
                          {t("使用 WebDAV 推荐值")}
                        </Button>
                      )}
                      <Button type="button" size="sm" variant="secondary" className="rounded-full" onClick={() => setFormData({
                        ...formData, rclone_args: Object.fromEntries(RCLONE_ARG_FIELDS.map(field => [field.key, ""])),
                      })}>{t("清空传输参数")}</Button>
                    </div>
                  </div>
                  {RCLONE_ARG_FIELDS.map((field) => (
                    <div key={field.key} className="space-y-1.5">
                      <Label htmlFor={`rclone-${field.key}`} className="text-xs">{t(field.label)}</Label>
                      <Input
                        id={`rclone-${field.key}`}
                        value={transferArgs[field.key] ?? ""}
                        onChange={(e) => {
                          setTransferExpanded(true);
                          setFormData({
                            ...formData,
                            rclone_args: {
                              ...(formData.rclone_args ?? {}),
                              [field.key]: e.target.value,
                            },
                          });
                        }}
                        placeholder={`${t("rclone 默认")} ${field.defaultValue}`}
                      />
                      <p className="text-[11px] text-muted-foreground">{t(field.description)}</p>
                    </div>
                  ))}
                </div>
              )}
            </SettingsGroup>
          </SettingsForm>
        </Sheet>
      </div>

      <div className="overflow-hidden rounded-3xl bg-card">
        <Table className="max-sm:table-fixed">
          <TableHeader>
            <TableRow>
              <TableHead>节点</TableHead>
              <TableHead className="hidden sm:table-cell">调度</TableHead>
              <TableHead className="w-24 sm:w-auto">同步状态</TableHead>
              <TableHead className="hidden md:table-cell">创建时间</TableHead>
              <TableHead className="w-20 text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {isLoading ? (
              <TableRow><TableCell colSpan={5} className="h-24 text-center">正在加载...</TableCell></TableRow>
            ) : policies?.length === 0 ? (
              <TableRow><TableCell colSpan={5} className="h-24 text-center text-muted-foreground">暂无备份策略</TableCell></TableRow>
            ) : (
              policies?.map((p) => (
                <TableRow key={p.id}>
                  <TableCell className="font-medium wrap-anywhere">
                    {agents?.find(a => a.id === p.agent_id)?.name || p.agent_id}
                    <div className="mt-1 text-xs font-normal text-muted-foreground">{p.repo_path}</div>
                    <div className="mt-1 text-xs font-normal text-muted-foreground sm:hidden">{describeCron(p.schedule)}</div>
                  </TableCell>
                  <TableCell className="hidden sm:table-cell">
                    <div className="space-y-0.5">
                      <div className="font-mono text-xs">{p.schedule}</div>
                      <div className="text-[10px] text-muted-foreground">{describeCron(p.schedule)}</div>
                    </div>
                  </TableCell>
                  <TableCell>
                    <StatusBadge status={p.synced ? "success" : "unsynced"} />
                  </TableCell>
                  <TableCell className="hidden md:table-cell text-xs text-muted-foreground">
                    {format(new Date(p.created_at), "yyyy-MM-dd HH:mm", { locale: zhCN })}
                  </TableCell>
                  <TableCell className="text-right">
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button variant="ghost" size="icon" className="rounded-full bg-muted/60" aria-label={`${p.repo_path} 操作`}><MoreHorizontal className="h-4 w-4" /></Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem onClick={() => handleEdit(p)}>
                          <Settings2 className="mr-2 h-4 w-4" /> 编辑
                        </DropdownMenuItem>
                        <DropdownMenuItem onClick={() => setConfirmBackupAgentId(p.agent_id)}>
                          <Play className="mr-2 h-4 w-4" /> 立即备份
                        </DropdownMenuItem>
                        <DropdownMenuItem className="text-destructive" onClick={() => setConfirmDeleteId(p.id)}>
                          <Trash2 className="mr-2 h-4 w-4" /> 删除
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </TableCell>
                </TableRow>
              ))
            )}
          </TableBody>
        </Table>
      </div>

      <ConfirmDialog
        open={!!confirmDeleteId}
        onOpenChange={(open) => !open && setConfirmDeleteId(null)}
        title="确认删除备份策略？"
        description="此操作将停止该节点的自动备份任务。存储中的备份数据不会被删除。"
        onConfirm={() => confirmDeleteId && deleteMutation.mutate(confirmDeleteId)}
        loading={deleteMutation.isPending}
      />

      <ConfirmDialog
        open={!!confirmBackupAgentId}
        onOpenChange={(open) => !open && setConfirmBackupAgentId(null)}
        title="确认立即备份"
        description={`将对节点 ${agents?.find(a => a.id === confirmBackupAgentId)?.name ?? confirmBackupAgentId} 发起立即备份请求。`}
        onConfirm={() => confirmBackupAgentId && backupMutation.mutate(confirmBackupAgentId)}
        loading={backupMutation.isPending}
        confirmText="立即备份"
      />
    </div>
  );
}
