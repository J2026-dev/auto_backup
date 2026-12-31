import { useEffect, useState } from "react";
import { Link, NavLink, Outlet, useLocation } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  Bell, Camera, ChevronUp, Database, History, KeyRound, LayoutDashboard,
  LogOut, Menu, Server, Settings, ShieldCheck, UserRound,
} from "lucide-react";
import { toast } from "sonner";
import { Brand } from "@/components/brand";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel,
  DropdownMenuSeparator, DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu";
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from "@/components/ui/sheet";
import { cn } from "@/lib/utils";
import { listAgents } from "@/services/agents";
import { logout } from "@/services/auth";
import type { AuthUser } from "@/types/api";

const groups = [
  { title: "", items: [{ label: "概览", icon: LayoutDashboard, path: "/" }] },
  { title: "备份管理", items: [
    { label: "节点管理", icon: Server, path: "/nodes" },
    { label: "存储配置", icon: Database, path: "/storage" },
    { label: "备份策略", icon: ShieldCheck, path: "/policies" },
  ] },
  { title: "任务与恢复", items: [
    { label: "任务历史", icon: History, path: "/tasks" },
    { label: "快照浏览", icon: Camera, path: "/snapshots" },
  ] },
  { title: "设置", items: [
    { label: "通知设置", icon: Bell, path: "/notifications" },
    { label: "系统管理", icon: Settings, path: "/system" },
  ] },
];

function Navigation({ close }: { close?: () => void }) {
  const agents = useQuery({ queryKey: ["agents"], queryFn: listAgents });
  const online = agents.data?.filter((agent) => agent.status === "online").length;

  return (
    <div className="flex min-h-0 flex-1 flex-col px-4">
      <Link to="/" onClick={close} className="pressable mx-3 my-6 flex w-fit rounded-md lg:my-8">
        <Brand />
      </Link>
      <nav aria-label="主导航" className="space-y-6 overflow-y-auto px-1 pb-6">
        {groups.map(({ title, items }) => (
          <div key={title} className="space-y-1">
            {title && <div className="mb-2 px-4 text-xs font-medium text-muted-foreground">{title}</div>}
            {items.map(({ path, icon: Icon, label }) => (
              <NavLink
                key={path}
                to={path}
                onClick={close}
                className={({ isActive }) => cn(
                  "pressable flex min-h-12 items-center gap-3.5 rounded-lg px-4 text-[15px] focus-visible:-outline-offset-2",
                  isActive ? "bg-accent font-semibold text-accent-foreground" : "font-medium hover:bg-muted",
                )}
              >
                <Icon className="size-5" aria-hidden="true" />
                {label}
                {path === "/nodes" && agents.isSuccess && !!agents.data?.length && (
                  <span className="ml-auto text-xs font-normal text-muted-foreground tabular-nums" title="在线节点 / 全部节点">
                    <span className="sr-only">在线节点：</span>{online}/{agents.data.length}
                  </span>
                )}
              </NavLink>
            ))}
          </div>
        ))}
      </nav>
    </div>
  );
}

function AccountMenu({ user }: { user: AuthUser }) {
  const client = useQueryClient();
  const signOut = useMutation({
    mutationFn: logout,
    onSuccess: () => {
      client.clear();
      window.location.replace("/login");
    },
    onError: () => toast.error("退出登录失败，请重试"),
  });

  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <button
          className="pressable flex items-center gap-3 rounded-full hover:bg-muted lg:w-full lg:rounded-lg lg:p-3"
          aria-label={`${user.username} 的账户菜单`}
          disabled={signOut.isPending}
        >
          <span className="grid size-10 shrink-0 place-items-center rounded-full bg-secondary text-secondary-foreground">
            <UserRound className="size-5" />
          </span>
          <span className="hidden truncate text-[15px] font-medium lg:block">{user.username}</span>
          <ChevronUp className="ml-auto hidden size-4 shrink-0 text-muted-foreground lg:block" />
        </button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" sideOffset={8} className="w-52">
        <DropdownMenuLabel className="truncate lg:hidden">{user.username}</DropdownMenuLabel>
        <DropdownMenuItem asChild>
          <Link to="/system"><KeyRound />修改密码</Link>
        </DropdownMenuItem>
        <DropdownMenuSeparator />
        <DropdownMenuItem className="text-destructive focus:bg-destructive/10 focus:text-destructive" onSelect={() => signOut.mutate()}>
          <LogOut />退出登录
        </DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

export function AppLayout({ user }: { user: AuthUser }) {
  const [open, setOpen] = useState(false);
  const { pathname } = useLocation();

  useEffect(() => {
    const active = groups.flatMap((group) => group.items).find((item) =>
      pathname === item.path || pathname.startsWith(item.path + "/")
    );
    document.title = active ? `${active.label} · auto_backup` : "auto_backup";
    document.documentElement.scrollTop = 0;
    return () => { document.title = "auto_backup"; };
  }, [pathname]);

  return (
    <div className="min-h-dvh lg:grid lg:grid-cols-[15rem_minmax(0,1fr)] xl:grid-cols-[16rem_minmax(0,1fr)]">
      <a href="#main" className="sr-only focus:not-sr-only focus:fixed focus:z-50 focus:bg-card focus:p-4">跳到主要内容</a>
      <aside className="sticky top-0 hidden h-dvh flex-col bg-card lg:flex">
        <Navigation />
        <div className="mx-5 border-t py-4"><AccountMenu user={user} /></div>
      </aside>
      <header className="sticky top-0 z-30 flex items-center justify-between bg-background/95 px-4 py-2.5 backdrop-blur-md lg:hidden">
        <Sheet open={open} onOpenChange={setOpen}>
          <SheetTrigger asChild>
            <Button variant="ghost" size="icon" aria-label="打开导航"><Menu className="size-5" /></Button>
          </SheetTrigger>
          <SheetContent side="left" aria-describedby={undefined} className="flex w-[min(19rem,88vw)] flex-col p-0">
            <SheetTitle className="sr-only">主导航</SheetTitle>
            <Navigation close={() => setOpen(false)} />
          </SheetContent>
        </Sheet>
        <Link to="/" className="flex rounded-md"><Brand className="gap-2 text-lg" /></Link>
        <AccountMenu user={user} />
      </header>
      <main id="main" tabIndex={-1} className="app-content mx-auto w-full min-w-0 max-w-[1440px] px-4 pt-4 pb-10 outline-none sm:px-7 lg:pt-9 xl:px-10 2xl:px-14">
        <Outlet />
      </main>
    </div>
  );
}
