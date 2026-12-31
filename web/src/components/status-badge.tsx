import { Badge } from "@/components/ui/badge";
import { cn } from "@/lib/utils";

const tones = {
  positive: "bg-success/10 text-success",
  negative: "bg-destructive/10 text-destructive",
  active: "bg-secondary text-secondary-foreground",
  waiting: "bg-warning/10 text-warning",
  quiet: "bg-muted text-muted-foreground",
};

const statuses = {
  online: ["在线", tones.positive],
  offline: ["离线", tones.quiet],
  success: ["已完成", tones.positive],
  succeeded: ["成功", tones.positive],
  failed: ["失败", tones.negative],
  running: ["运行中", tones.active],
  syncing: ["同步中", tones.active],
  dispatched: ["已下发", tones.active],
  unsynced: ["待同步", tones.waiting],
  pending: ["等待中", tones.waiting],
  timeout: ["超时", tones.waiting],
  queued: ["已排队", tones.quiet],
  cancelled: ["已取消", tones.quiet],
};

export function StatusBadge({ status, className }: { status: keyof typeof statuses; className?: string }) {
  const [label, tone] = statuses[status] ?? [status, tones.quiet];
  return (
    <Badge className={cn(tone, className)}>
      <span aria-hidden="true" className="size-1.5 rounded-full bg-current" />
      {label}
    </Badge>
  );
}
