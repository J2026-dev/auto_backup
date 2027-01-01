import { useState, type FormEvent, type ReactNode } from "react";
import { useMutation } from "@tanstack/react-query";
import { Eye, EyeOff, LoaderCircle, LockKeyhole, UserRound } from "lucide-react";
import { Brand } from "@/components/brand";
import { ErrorPanel } from "@/components/error-panel";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { initAdmin, login } from "@/services/auth";
import { passwordHint, validNewPassword } from "@/lib/password";
import type { AuthCredentials, InitCredentials } from "@/types/api";
import { ApiError } from "@/services/http";

export function AuthPanel({ children }: { children: ReactNode }) {
  return (
    <main className="grid min-h-dvh place-items-center px-4 py-8">
      <div className="w-full max-w-[27rem]">
        <div className="mb-8 flex justify-center"><Brand className="text-2xl" /></div>
        <Card className="rounded-3xl px-6 py-8 sm:p-10">{children}</Card>
      </div>
    </main>
  );
}

function PasswordField({ setup, confirm = false }: { setup: boolean; confirm?: boolean }) {
  const [visible, setVisible] = useState(false);
  const id = confirm ? "confirmPassword" : "password";
  const label = confirm ? "确认密码" : "密码";
  const Icon = visible ? EyeOff : Eye;

  return (
    <div className="space-y-2">
      <Label htmlFor={id}>{label}</Label>
      <div className="relative">
        <LockKeyhole aria-hidden="true" className="pointer-events-none absolute top-1/2 left-4 size-[18px] -translate-y-1/2 text-muted-foreground" />
        <Input
          id={id} name={id} type={visible ? "text" : "password"} required
          autoComplete={setup ? "new-password" : "current-password"}
          placeholder={confirm ? "请再次输入密码" : setup ? "12 到 72 字节（UTF-8）" : "请输入密码"}
          className="h-12 px-12"
        />
        <Button
          type="button" variant="ghost" size="icon"
          aria-label={`${visible ? "隐藏" : "显示"}${label}`}
          className="absolute top-1 right-1 text-muted-foreground hover:bg-border"
          onClick={() => setVisible(!visible)}
        >
          <Icon className="size-[18px]" />
        </Button>
      </div>
    </div>
  );
}

export interface AuthPageProps {
  onComplete: () => void;
}

export function AuthForm({ setup, onComplete }: AuthPageProps & { setup: boolean }) {
  const [error, setError] = useState<string | null>(null);
  const mutation = useMutation({
    gcTime: 0,
    mutationFn: (body: AuthCredentials | InitCredentials) =>
      "bootstrap_token" in body ? initAdmin(body) : login(body),
    onSuccess: () => onComplete(),
    onError: (err) => {
      if (setup && err instanceof ApiError && err.status === 403) setError("初始化令牌无效，请重新读取 bootstrap.token。");
      else if (err instanceof ApiError && err.status === 401) setError("用户名或密码不正确，请重新输入。");
      else if (err.message === "system already initialized") setError("管理员已初始化，请刷新页面后登录。");
      else setError(err instanceof ApiError ? err.message : "无法连接到服务，请检查网络后重试。");
    },
  });

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (mutation.isPending) return;
    const values = new FormData(event.currentTarget);
    const username = String(values.get("username") ?? "");
    const password = String(values.get("password") ?? "");
    if (!username.trim()) return setError("请输入用户名。");
    const bootstrap_token = String(values.get("bootstrap_token") ?? "").trim();
    if (setup && !bootstrap_token) return setError("请输入初始化令牌。");
    if (setup && !validNewPassword(password)) return setError(passwordHint);
    if (setup && password !== values.get("confirmPassword")) return setError("两次输入的密码不一致。");
    setError(null);
    mutation.mutate(setup ? { username, password, bootstrap_token } : { username, password });
  }

  return (
    <AuthPanel>
      <h1 className="text-[1.75rem] leading-tight font-semibold tracking-tight">{setup ? "初始化管理员" : "登录控制台"}</h1>
      <p className="mt-2 text-sm leading-relaxed text-muted-foreground">
        {setup ? "首次使用，请创建管理员账户。" : "使用管理员账户登录，管理备份与恢复。"}
      </p>
      <form className="mt-7 space-y-5" onSubmit={submit} onChange={() => error && setError(null)}>
        <fieldset className="min-w-0 space-y-5" disabled={mutation.isPending}>
          <div className="space-y-2">
            <Label htmlFor="username">用户名</Label>
            <div className="relative">
              <UserRound aria-hidden="true" className="pointer-events-none absolute top-1/2 left-4 size-[18px] -translate-y-1/2 text-muted-foreground" />
              <Input
                id="username" name="username" defaultValue="admin" autoComplete="username"
                autoCapitalize="none" spellCheck={false} required className="h-12 pl-12" placeholder="请输入用户名"
              />
            </div>
          </div>
          {setup && (
            <div className="space-y-2">
              <Label htmlFor="bootstrap_token">初始化令牌</Label>
              <Input id="bootstrap_token" name="bootstrap_token" type="password" autoComplete="off"
                required className="h-12" placeholder="请输入 bootstrap_token" aria-describedby="bootstrap-help" />
              <div id="bootstrap-help" className="space-y-1 text-xs leading-relaxed text-muted-foreground">
                <p>在主控服务器执行：</p>
                <code className="block break-all select-all">docker exec auto_backup cat /data/bootstrap.token</code>
                <p>也可直接读取主控数据目录中的 bootstrap.token。初始化前重启主控会刷新令牌，首次初始化成功后令牌文件会被删除。</p>
              </div>
            </div>
          )}
          <PasswordField setup={setup} />
          {setup && <PasswordField setup confirm />}
        </fieldset>
        <ErrorPanel error={error} title={setup ? "初始化失败" : "登录失败"} />
        <Button className="mt-2 w-full" size="lg" type="submit" disabled={mutation.isPending}>
          {mutation.isPending && <LoaderCircle className="motion-safe:animate-spin" />}
          {mutation.isPending ? (setup ? "正在初始化…" : "正在登录…") : (setup ? "完成设置" : "登录")}
        </Button>
      </form>
    </AuthPanel>
  );
}
