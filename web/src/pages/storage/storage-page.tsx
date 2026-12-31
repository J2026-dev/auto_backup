import { useState } from "react";
import { useQuery, useMutation, useQueryClient } from "@tanstack/react-query";
import { listStorage, createStorage, updateStorage, deleteStorage, testUnsavedStorage, testSavedStorage, listProviders } from "@/services/storage";
import type { StorageConfig, StorageInput, StorageTestInput } from "@/types/storage";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { Plus, Settings2, Trash2, MoreHorizontal, CheckCircle2, FileCheck2 } from "lucide-react";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Sheet, SheetTrigger } from "@/components/ui/sheet";
import { SettingsForm, SettingsGroup } from "./settings-form";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { ConfirmDialog } from "@/components/confirm-dialog";
import { ErrorPanel } from "@/components/error-panel";
import { format } from "date-fns";
import { toast } from "sonner";
import { ConfigRow, isSecret, prepareStorage, REDACTED, STORAGE_TEMPLATES, WEBDAV_VENDORS, webdavFirst, webdavOrigin } from "./storage-form";

type TestTarget = { label: string; write: boolean } & (
  | { id: string; draft?: undefined }
  | { id?: string; draft: StorageTestInput }
);

function runTest({ id, draft, write }: TestTarget) {
  if (!draft) return write ? testSavedStorage(id, { verify_write: true }) : testSavedStorage(id);
  const body = write ? { ...draft, verify_write: true } : draft;
  return id ? testSavedStorage(id, body) : testUnsavedStorage(body);
}

function testLabel(write: boolean) {
  return write ? "写入、下载校验与删除" : "列目录测试";
}

export function StoragePage() {
  const queryClient = useQueryClient();
  const [open, setOpen] = useState(false);
  const [editing, setEditing] = useState<StorageConfig>();
  const [confirmDeleteId, setConfirmDeleteId] = useState<string | null>(null);
  const [confirmWrite, setConfirmWrite] = useState<TestTarget>();
  const [name, setName] = useState("");
  const [type, setType] = useState("webdav");
  const [drafts, setDrafts] = useState<Record<string, ConfigRow[]>>({});
  const [validationError, setValidationError] = useState("");
  const template = Object.hasOwn(STORAGE_TEMPLATES, type) ? STORAGE_TEMPLATES[type] : undefined;
  const rows = Object.hasOwn(drafts, type) ? drafts[type] : Object.entries(template?.defaults ?? {});
  const config = Object.fromEntries(rows);
  const webdav = type === "webdav";
  const changedOrigin = webdav && editing?.rclone_type === type &&
    webdavOrigin(config.url ?? "") !== webdavOrigin(editing.rclone_config.url ?? "");

  const { data: storageList, isLoading, error } = useQuery({ queryKey: ["storage"], queryFn: listStorage });
  const { data: s3Providers } = useQuery({ queryKey: ["s3-providers"], queryFn: listProviders, enabled: open && type === "s3" });

  const test = useMutation({ mutationFn: runTest, retry: false });
  const save = useMutation({
    mutationFn: (data: StorageInput) => editing ? updateStorage(editing.id, data) : createStorage(data),
    onSuccess: () => {
      toast.success(editing ? "存储配置已更新" : "存储配置已创建");
      closeDrawer();
      queryClient.invalidateQueries({ queryKey: ["storage"] });
    },
  });
  const remove = useMutation({
    mutationFn: deleteStorage,
    onSuccess: () => {
      setConfirmDeleteId(null);
      queryClient.invalidateQueries({ queryKey: ["storage"] });
      toast.success("存储配置已删除");
    },
    onError: (error) => toast.error("删除存储失败", { description: error.message }),
  });

  function clearFeedback() {
    setValidationError("");
    test.reset();
    save.reset();
  }

  function closeDrawer() {
    setOpen(false);
    setEditing(undefined);
    setName("");
    setType("webdav");
    setDrafts({});
    clearFeedback();
  }

  function edit(storage: StorageConfig) {
    clearFeedback();
    setEditing(storage);
    setName(storage.name);
    setType(storage.rclone_type);
    setDrafts({ [storage.rclone_type]: Object.entries(storage.rclone_config) });
    setOpen(true);
  }

  function updateRows(next: ConfigRow[]) {
    clearFeedback();
    setDrafts({ ...drafts, [type]: next });
  }

  function savedSecret(key: string) {
    return isSecret(key) && editing?.rclone_type === type && editing.rclone_config[key] === REDACTED;
  }

  function changeValue(key: string, value: string, index = rows.findIndex(([k]) => k === key)) {
    const next = [...rows];
    const keep = savedSecret(key);
    next[index < 0 ? rows.length : index] = [key, !value && keep ? REDACTED : value];
    updateRows(next);
  }

  function submit(action: "save" | "test" | "write") {
    if (save.isPending || test.isPending) return;
    clearFeedback();
    try {
      const data = prepareStorage(name, type, rows, editing);
      if (action === "save") {
        if (!data.name) throw new Error("请填写存储名称。");
        save.mutate(data);
        return;
      }
      const target = {
        id: editing?.id,
        label: webdav ? data.rclone_config.url : data.name,
        draft: { rclone_type: type, rclone_config: data.rclone_config },
        write: action === "write",
      };
      if (target.write) setConfirmWrite(target);
      else test.mutate(target);
    } catch (err) {
      setValidationError((err as Error).message);
    }
  }

  const busy = test.isPending || save.isPending;
  const result = test.variables && (
    <p role="status" className={`max-h-28 overflow-auto break-all text-sm ${test.isPending ? "text-muted-foreground" : test.data?.ok ? "text-success" : "text-destructive"}`}>
      {!test.variables.draft && `${test.variables.label} · `}{testLabel(test.variables.write)}
      {test.isPending ? "中…" : test.data?.ok ? "通过" : `失败：${test.error?.message || test.data?.error || "未知错误"}`}
      {test.data && `（${test.data.latency_ms} ms）`}
    </p>
  );

  function valueInput(key: string, value: string, index?: number, placeholder?: string) {
    const secret = isSecret(key);
    const masked = value === REDACTED && savedSecret(key);
    return (
      <Input
        id={index === undefined ? `field-${key}` : undefined}
        aria-label={index !== undefined ? `参数值 ${key}` : undefined}
        className="min-w-0"
        type={secret ? "password" : "text"}
        autoComplete={secret ? "new-password" : "off"}
        value={masked ? "" : value}
        onChange={(e) => changeValue(key, e.target.value, index)}
        placeholder={masked ? (changedOrigin ? "服务器已变更，请重新输入" : "已保存，留空保留") : placeholder}
      />
    );
  }

  return (
    <div className="min-w-0 space-y-4 sm:space-y-5">
      <div className="flex items-center justify-between">
        <h1 className="text-2xl font-semibold tracking-tight">存储配置</h1>
        <Sheet open={open} onOpenChange={(next) => {
          if (busy) return;
          if (next) { clearFeedback(); setOpen(true); }
          else closeDrawer();
        }}>
          <SheetTrigger asChild>
            <Button className="rounded-full px-5" disabled={busy}><Plus className="h-4 w-4" /> 添加存储</Button>
          </SheetTrigger>
          <SettingsForm
            title={editing ? "编辑存储" : "添加新存储"}
            description={editing ? "测试当前草稿不会保存修改。" : "配置用于存放备份数据的 rclone 存储。"}
            label="存储配置表单"
            onSubmit={(e) => { e.preventDefault(); submit("save"); }}
            disabled={busy}
            error={validationError || save.error?.message}
            actions={
              <>
                {test.variables?.draft && result}
                <p className="text-xs leading-relaxed text-muted-foreground">测试连接仅列目录，不写入文件。{webdav && "写入校验需另行确认。"}</p>
                <div className="flex flex-wrap gap-2">
                  <Button type="button" variant="secondary" className="h-11 flex-1 rounded-full bg-muted px-3 text-foreground hover:bg-muted/80" disabled={busy} onClick={() => submit("test")}>测试连接</Button>
                  {webdav && <Button type="button" variant="secondary" className="h-11 flex-1 rounded-full px-3" disabled={busy} onClick={() => submit("write")}>写入校验</Button>}
                  <Button type="submit" className="h-11 flex-1 rounded-full px-3 max-[350px]:basis-full" disabled={busy}>{save.isPending ? "正在保存…" : "保存配置"}</Button>
                </div>
              </>
            }
          >
            <SettingsGroup>
              <div className="grid min-w-0 gap-4 sm:grid-cols-2">
                <div className="space-y-2">
                  <Label htmlFor="name">名称</Label>
                  <Input id="name" placeholder="如：家庭云备份" value={name} onChange={(e) => { setName(e.target.value); setValidationError(""); save.reset(); }} required />
                </div>
                <div className="space-y-2">
                  <Label htmlFor="type">存储类型</Label>
                  <Select value={template ? type : "other"} disabled={busy} onValueChange={(value) => {
                    clearFeedback();
                    setType(value === "other" ? "" : value);
                  }}>
                    <SelectTrigger id="type"><SelectValue /></SelectTrigger>
                    <SelectContent>
                      {Object.entries(STORAGE_TEMPLATES).map(([key, item]) => <SelectItem key={key} value={key}>{item.name}</SelectItem>)}
                      <SelectItem value="other">其他 (手动配置)</SelectItem>
                    </SelectContent>
                  </Select>
                  {!template && <Input aria-label="rclone 后端类型" placeholder="rclone 后端类型，如 b2" value={type} onChange={(e) => {
                    clearFeedback();
                    setType(e.target.value.trim().toLowerCase());
                  }} />}
                </div>
              </div>
            </SettingsGroup>
            <SettingsGroup title={webdav ? "WebDAV 连接" : "连接参数"}>
              {webdav && (
                <div className="space-y-1.5 text-xs leading-relaxed text-muted-foreground wrap-anywhere">
                  <p>请使用不含查询参数或片段的 WebDAV 目录地址，不要填写登录页。{config.vendor === "nextcloud" ? "Nextcloud 通常以 /remote.php/dav/files/用户名/ 结尾。" : "不确定服务商时选通用 WebDAV。"}</p>
                  <p>建议使用 HTTPS 和专用应用密码，不要把凭据写在 URL 中。匿名访问或使用高级参数 bearer_token 时，账号和密码均留空。</p>
                  {/^http:/i.test(config.url?.trim()) && <p className="text-destructive">HTTP 不加密传输，凭据和数据可能泄露。</p>}
                </div>
              )}
              {editing && <p className="text-xs text-muted-foreground">已保存的密钥留空保留。更换类型或 WebDAV 协议、主机、端口后，需重新输入密钥。</p>}
              <Tabs key={template ? type : "other"} defaultValue={template ? "template" : "advanced"}>
                {template && <TabsList className="grid w-full grid-cols-2 rounded-full bg-muted/70 [&_button]:rounded-full [&_button[data-state=active]]:bg-card [&_button[data-state=active]]:text-primary">
                  <TabsTrigger value="template">模板模式</TabsTrigger>
                  <TabsTrigger value="advanced">高级模式</TabsTrigger>
                </TabsList>}
                <TabsContent value="template" className="space-y-4 pt-2">
                  {template?.fields.length === 0 && <p className="text-sm text-muted-foreground">此类型无需额外字段配置。</p>}
                  {template?.fields.map(({ key, label, placeholder }) => {
                    const options = key === "vendor" ? WEBDAV_VENDORS : key === "provider" ? s3Providers?.map(p => ({ value: p.value, label: p.help })) : undefined;
                    const value = config[key] || (key === "vendor" ? "other" : "");
                    return (
                      <div key={key} className="space-y-2">
                        <Label htmlFor={`field-${key}`}>{label}</Label>
                        {options?.length ? (
                          <Select disabled={busy} value={value} onValueChange={(val) => changeValue(key, val)}>
                            <SelectTrigger id={`field-${key}`}><SelectValue /></SelectTrigger>
                            <SelectContent>
                              {value && !options.some(o => o.value === value) && <SelectItem value={value}>{value}</SelectItem>}
                              {options.map(o => <SelectItem key={o.value} value={o.value}>{o.label ? `${o.label} · ${o.value}` : o.value}</SelectItem>)}
                            </SelectContent>
                          </Select>
                        ) : valueInput(key, value, undefined, placeholder)}
                      </div>
                    );
                  })}
                </TabsContent>
                <TabsContent value="advanced" className="space-y-3 pt-2">
                  <p className="text-xs text-muted-foreground">直接编辑 rclone 参数，与模板同步。删除参数后保存会移除该项。</p>
                  {rows.map(([key, value], i) => (
                    <div key={i} className="grid min-w-0 grid-cols-[minmax(0,2fr)_minmax(0,3fr)_auto] gap-2">
                      <Input className="min-w-0" aria-label={`参数名 ${i + 1}`} placeholder="参数名" value={key}
                        readOnly={isSecret(key) && !!value}
                        onChange={(e) => updateRows(rows.map((row, j) => i === j ? [e.target.value, value] : row))} />
                      {valueInput(key, value, i, "参数值")}
                      <Button type="button" variant="ghost" size="icon" className="rounded-full bg-muted/60" aria-label={`移除 ${key}`} onClick={() => updateRows(rows.filter((_, j) => i !== j))}><Trash2 /></Button>
                    </div>
                  ))}
                  <Button type="button" variant="secondary" disabled={!type} className="w-full rounded-full text-primary" onClick={() => updateRows([...rows, ["", ""]])}><Plus className="mr-2" />添加配置项</Button>
                </TabsContent>
              </Tabs>
            </SettingsGroup>
          </SettingsForm>
        </Sheet>
      </div>
      <ErrorPanel error={error?.message ?? null} />
      {!test.variables?.draft && result && <div className="rounded-2xl bg-card px-5 py-3">{result}</div>}
      <div className="overflow-hidden rounded-3xl bg-card">
        <Table className="max-sm:table-fixed">
          <TableHeader>
            <TableRow>
              <TableHead>名称</TableHead>
              <TableHead className="w-28 sm:w-auto">类型</TableHead>
              <TableHead className="hidden md:table-cell">创建时间</TableHead>
              <TableHead className="w-20 text-right">操作</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {isLoading ? (
              <TableRow><TableCell colSpan={4} className="h-24 text-center">正在加载...</TableCell></TableRow>
            ) : storageList?.length === 0 ? (
              <TableRow><TableCell colSpan={4} className="h-24 text-center text-muted-foreground">暂无存储配置</TableCell></TableRow>
            ) : (
              webdavFirst(storageList).map((s) => (
                <TableRow key={s.id}>
                  <TableCell className="font-medium wrap-anywhere">{s.name}</TableCell>
                  <TableCell className="wrap-anywhere">
                    {s.rclone_type === "webdav" ? (
                      <span className="inline-block rounded-full bg-secondary px-3 py-1 text-xs font-medium text-secondary-foreground">WebDAV</span>
                    ) : s.rclone_type}
                  </TableCell>
                  <TableCell className="hidden md:table-cell text-xs text-muted-foreground">
                    {format(new Date(s.created_at), "yyyy-MM-dd HH:mm")}
                  </TableCell>
                  <TableCell className="py-3 text-right">
                    <DropdownMenu>
                      <DropdownMenuTrigger asChild>
                        <Button variant="ghost" size="icon" aria-label={`${s.name} 操作`} disabled={busy}><MoreHorizontal /></Button>
                      </DropdownMenuTrigger>
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem onClick={() => test.mutate({ id: s.id, label: s.name, write: false })}>
                          <CheckCircle2 className="mr-2 h-4 w-4" /> 测试连接（仅列目录）
                        </DropdownMenuItem>
                        {s.rclone_type === "webdav" && <DropdownMenuItem onClick={() => setConfirmWrite({ id: s.id, label: s.name, write: true })}>
                          <FileCheck2 className="mr-2 h-4 w-4" /> 写入校验
                        </DropdownMenuItem>}
                        <DropdownMenuItem onClick={() => edit(s)}>
                          <Settings2 className="mr-2 h-4 w-4" /> 编辑
                        </DropdownMenuItem>
                        <DropdownMenuItem className="text-destructive" onClick={() => setConfirmDeleteId(s.id)}>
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
        open={!!confirmWrite}
        onOpenChange={(next) => !next && setConfirmWrite(undefined)}
        title="确认在 WebDAV 写入临时文件？"
        description={`将在「${confirmWrite?.label}」写入临时文件，下载校验内容后删除。需要写入、读取和删除权限；若中断或删除失败，可能留下临时文件。`}
        confirmText="确认写入并校验"
        variant="default"
        onConfirm={() => {
          if (confirmWrite) test.mutate(confirmWrite);
          setConfirmWrite(undefined);
        }}
      />
      <ConfirmDialog
        open={!!confirmDeleteId}
        onOpenChange={(next) => !next && setConfirmDeleteId(null)}
        title="确认删除存储配置？"
        description="正在被策略引用的存储无法删除。此操作不可撤销。"
        onConfirm={() => confirmDeleteId && remove.mutate(confirmDeleteId)}
        loading={remove.isPending}
      />
    </div>
  );
}
