import { useQuery } from "@tanstack/react-query";
import {
  ArrowDownToLine, ArrowUpFromLine, ChevronRight, CircleAlert, Database,
  History, RefreshCw, Server, Plus, ShieldCheck, ShieldPlus, type LucideIcon,
} from "lucide-react";
import { Link } from "react-router-dom";
import { EmptyState } from "@/components/empty-state";
import { StatusBadge } from "@/components/status-badge";
import { Button } from "@/components/ui/button";
import { Card } from "@/components/ui/card";
import { Skeleton } from "@/components/ui/skeleton";
import { safeFormatDate } from "@/lib/date";
import { cn } from "@/lib/utils";
import { listAgents } from "@/services/agents";
import { checkReady } from "@/services/health";
import { listPolicies } from "@/services/policies";
import { listTasks } from "@/services/tasks";
import type { Agent } from "@/types/agent";
import type { TaskHistory } from "@/types/task";

const limit = 200;
const refetchInterval = 30_000;
const summaryClass = "pressable flex min-w-0 flex-col rounded-2xl bg-card p-4 hover:bg-card/75 sm:p-6";
const actions = [
  { to: "/nodes", icon: Plus, label: "添加节点", hint: "接入需要备份的设备", tone: "bg-secondary text-primary" },
  { to: "/storage", icon: Database, label: "添加存储", hint: "配置备份数据的存放位置", tone: "bg-success/10 text-success" },
  { to: "/policies", icon: ShieldPlus, label: "创建策略", hint: "设置备份目录与执行计划", tone: "bg-violet-500/10 text-violet-600 dark:text-violet-300" },
];

export function DashboardPage() {
  const agents = useQuery({ queryKey: ["agents"], queryFn: listAgents, refetchInterval });
  const policies = useQuery({ queryKey: ["policies"], queryFn: () => listPolicies(), refetchInterval });
  const tasks = useQuery({ queryKey: ["tasks", { limit }], queryFn: () => listTasks({ limit }), refetchInterval });
  const ready = useQuery({ queryKey: ["ready"], queryFn: checkReady, refetchInterval });
  const queries = [agents, policies, tasks, ready];
  const refreshing = queries.some((query) => query.isFetching);
  const updated = Math.min(...queries.map((query) => query.dataUpdatedAt));
  const hasError = queries.some((query) => query.isError);
  const readyText = ready.isPending ? "正在检查" : ready.isError ? "状态未知" : ready.data.ok ? "系统正常" : "系统未就绪";

  return (
    <div className="space-y-4 sm:space-y-5">
      <div className="mb-6 flex items-center justify-between gap-2 sm:mb-8">
        <div className="flex items-center gap-3">
          <h1>概览</h1>
          <Link
            to="/system"
            title="查看系统状态"
            className={cn(
              "pressable inline-flex items-center gap-2 rounded-full px-3 py-1.5 text-[13px] font-medium",
              ready.isPending ? "bg-muted text-muted-foreground" : ready.isSuccess && ready.data.ok
                ? "bg-success/10 text-success" : "bg-destructive/10 text-destructive",
            )}
          >
            <span className="size-1.5 rounded-full bg-current" />{readyText}
          </Link>
        </div>
        <div className="flex items-center gap-4">
          {updated > 0 && !hasError && (
            <span className="hidden text-sm text-muted-foreground tabular-nums sm:block">
              更新于 {safeFormatDate(new Date(updated).toISOString(), "HH:mm:ss")}
            </span>
          )}
          <Button
            variant="outline" size="icon" className="bg-card" aria-label="刷新概览" title="刷新概览"
            disabled={refreshing} onClick={() => queries.forEach((query) => void query.refetch())}
          >
            <RefreshCw className={cn("size-[18px]", refreshing && "motion-safe:animate-spin")} />
          </Button>
        </div>
      </div>

      {(hasError || (ready.isSuccess && !ready.data.ok)) && (
        <div role="alert" className="flex items-center gap-3 rounded-lg bg-destructive/10 px-4 py-3 text-sm wrap-anywhere text-destructive">
          <CircleAlert className="size-5 shrink-0" />
          {hasError ? "部分数据未能更新，请刷新重试。" : ready.data?.error || "系统尚未就绪，请检查系统状态。"}
        </div>
      )}

      <div className="grid grid-cols-2 gap-3 sm:gap-5 md:grid-cols-[1fr_1fr_1.25fr]">
        <RatioCard
          to="/nodes" icon={Server} label="在线节点" remainder="离线" empty="暂无节点"
          count={agents.data?.filter((agent) => agent.status === "online").length}
          total={agents.data?.length} pending={agents.isPending}
        />
        <RatioCard
          to="/policies" icon={ShieldCheck} label="策略同步" remainder="待同步" empty="暂无策略"
          count={policies.data?.filter((policy) => policy.synced).length}
          total={policies.data?.length} pending={policies.isPending}
        />
        <Link to="/tasks" className={cn(summaryClass, "col-span-2 md:col-span-1")}>
          <div className="flex items-center justify-between gap-2">
            <h2 className="text-[15px] font-medium">近 24 小时任务</h2>
            <ChevronRight aria-hidden="true" className="size-4 text-muted-foreground" />
          </div>
          {tasks.data ? <TaskSummary tasks={tasks.data} now={tasks.dataUpdatedAt} /> : <Placeholder pending={tasks.isPending} />}
        </Link>
      </div>

      <div className="grid items-start gap-4 sm:gap-5 md:grid-cols-[1fr_1fr_1.25fr]">
        <Card className="md:col-span-2">
          <div className="flex items-center justify-between gap-3 px-5 pt-4 pb-2 sm:px-6 sm:pt-5">
            <h2 className="text-lg font-semibold">最近任务</h2>
            <Link to="/tasks" className="pressable flex min-h-10 items-center gap-1 rounded-md text-sm font-medium text-primary hover:underline">
              查看全部<ChevronRight className="size-4" />
            </Link>
          </div>
          {tasks.data ? (
            <RecentTasks tasks={tasks.data.slice(0, 10)} agents={agents.data ?? []} />
          ) : (
            <div className="px-6 pb-6"><Placeholder pending={tasks.isPending} /></div>
          )}
        </Card>
        <Card className="max-md:row-start-1">
          <h2 className="px-5 pt-5 text-lg font-semibold sm:px-6 sm:pt-6">快捷操作</h2>
          <div className="grid grid-cols-3 px-2 py-3 md:grid-cols-1 md:divide-y md:px-4">
            {actions.map(({ to, icon: Icon, label, hint, tone }) => (
              <Link key={to} to={to} className="pressable flex flex-col items-center gap-2 rounded-md p-2 hover:bg-muted md:flex-row md:gap-3 md:py-4">
                <span className={cn("grid size-10 shrink-0 place-items-center rounded-full", tone)}><Icon className="size-5" /></span>
                <span className="text-sm font-medium md:text-[15px]">
                  {label}
                  <span className="mt-1 hidden text-xs leading-relaxed font-normal text-muted-foreground md:block">{hint}</span>
                </span>
                <ChevronRight className="ml-auto hidden size-4 shrink-0 text-muted-foreground md:block" />
              </Link>
            ))}
          </div>
        </Card>
      </div>
    </div>
  );
}

function Placeholder({ pending }: { pending: boolean }) {
  return pending ? (
    <div role="status" className="my-6 space-y-4">
      <span className="sr-only">加载中</span>
      <Skeleton className="h-8 w-2/3" /><Skeleton className="h-3" />
    </div>
  ) : <p className="my-8 text-sm text-muted-foreground">数据不可用</p>;
}

interface RatioCardProps {
  to: string;
  icon: LucideIcon;
  label: string;
  remainder: string;
  empty: string;
  count?: number;
  total?: number;
  pending: boolean;
}

function RatioCard({ to, icon: Icon, label, remainder, empty, count, total, pending }: RatioCardProps) {
  return (
    <Link to={to} className={summaryClass}>
      <div className="flex items-center gap-2 sm:gap-3">
        <span className="grid size-8 shrink-0 place-items-center rounded-full bg-secondary text-primary sm:size-9"><Icon className="size-[18px]" /></span>
        <h2 className="text-sm font-medium sm:text-[15px]">{label}</h2>
        <ChevronRight className="ml-auto hidden size-4 text-muted-foreground sm:block" />
      </div>
      {count === undefined || total === undefined ? <Placeholder pending={pending} /> : (
        <div className="mt-auto pt-5">
          <div className="flex flex-wrap items-baseline gap-2 tabular-nums">
            <span className="text-[2rem] leading-none font-semibold tracking-tight sm:text-[2.25rem]">{count}</span>
            <span className="text-base text-muted-foreground">/ {total}</span>
          </div>
          <div className="mt-4 h-1.5 overflow-hidden rounded-full bg-muted" aria-hidden="true">
            <div className="h-full rounded-full bg-primary transition-[width]" style={{ width: `${total ? (count / total) * 100 : 0}%` }} />
          </div>
          <p className={cn("mt-2.5 text-[13px]", count < total ? "text-warning" : "text-muted-foreground")}>
            {total ? `${total - count} ${remainder}` : empty}
          </p>
        </div>
      )}
    </Link>
  );
}

function TaskSummary({ tasks, now }: { tasks: TaskHistory[]; now: number }) {
  const recent = tasks.filter(({ created_at }) => {
    const age = now - Date.parse(created_at);
    return age >= 0 && age < 86_400_000;
  });
  const total = recent.length;
  const success = recent.filter((task) => task.status === "success").length;
  const failed = recent.filter((task) => task.status === "failed").length;
  const breakdown = [
    { label: "成功", value: success, color: "text-success", offset: 0 },
    { label: "失败", value: failed, color: "text-destructive", offset: success },
    { label: "其他", value: total - success - failed, color: "text-muted-foreground", offset: success + failed },
  ];

  return (
    <div className="my-auto pt-4">
      <div className="flex items-center justify-around gap-5">
        <div className="relative grid size-24 shrink-0 place-items-center xl:size-28">
          <svg viewBox="0 0 100 100" aria-hidden="true" className="absolute inset-0 size-full -rotate-90 fill-none stroke-current" strokeWidth="9">
            <circle cx="50" cy="50" r="44" className="text-muted" />
            {breakdown.map(({ label, value, color, offset }) => value > 0 && (
              <circle key={label} cx="50" cy="50" r="44" pathLength={total} strokeDasharray={`${value} ${total}`} strokeDashoffset={-offset} className={color} />
            ))}
          </svg>
          <span className="text-2xl font-semibold tabular-nums"><span className="sr-only">共 </span>{total}</span>
        </div>
        <dl className="w-full max-w-40 space-y-2 text-sm">
          {breakdown.map(({ label, value, color }) => (
            <div key={label} className="flex items-center justify-between gap-2">
              <dt className="flex items-center gap-2 whitespace-nowrap text-muted-foreground"><span className={cn("size-2 rounded-full bg-current", color)} />{label}</dt>
              <dd className="font-medium tabular-nums">{value}</dd>
            </div>
          ))}
        </dl>
      </div>
      {tasks.length >= limit && <p className="mt-2 text-xs text-muted-foreground">仅统计最新 {limit} 条记录</p>}
    </div>
  );
}

function RecentTasks({ tasks, agents }: { tasks: TaskHistory[]; agents: Agent[] }) {
  if (!tasks.length) {
    return <EmptyState icon={<History />} title="暂无任务记录" description="执行备份或恢复后，可在这里查看任务状态。" className="min-h-64" />;
  }
  return (
    <ul className="divide-y px-4 pb-3 sm:px-6">
      {tasks.map((task) => {
        const backup = task.type === "backup";
        const Icon = backup ? ArrowUpFromLine : ArrowDownToLine;
        const name = agents.find((agent) => agent.id === task.agent_id)?.name || task.agent_id;
        return (
          <li key={task.id}>
            <Link to={`/tasks?agent_id=${encodeURIComponent(task.agent_id)}`} className="pressable -mx-2 flex items-center gap-3 rounded-md px-2 py-4 hover:bg-muted/60 sm:gap-4">
              <span className="grid size-10 shrink-0 place-items-center rounded-full bg-muted text-muted-foreground"><Icon className="size-[18px]" /></span>
              <span className="min-w-0 flex-1">
                <span className="block truncate text-[15px] font-medium" title={name}>{name}</span>
                <span className="mt-1 block text-xs text-muted-foreground tabular-nums sm:text-[13px]">
                  {backup ? "备份" : "恢复"} · <time dateTime={task.created_at} title={safeFormatDate(task.created_at, "yyyy-MM-dd HH:mm:ss")}>{safeFormatDate(task.created_at, "MM-dd HH:mm")}</time>
                </span>
              </span>
              <StatusBadge status={task.status} />
              <ChevronRight className="hidden size-4 text-muted-foreground sm:block" />
            </Link>
          </li>
        );
      })}
    </ul>
  );
}
