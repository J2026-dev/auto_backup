import { cn } from "@/lib/utils";

export function Brand({ className }: { className?: string }) {
  return (
    <span className={cn("inline-flex items-center gap-3 text-xl font-semibold tracking-tight", className)}>
      <svg className="size-[1.9em] shrink-0" viewBox="0 0 40 40" aria-hidden="true">
        <rect width="40" height="40" rx="12" fill="#1467ed" />
        <path
          d="M14 28a7 7 0 0 1-2-13.7A9 9 0 0 1 29 16a6 6 0 0 1-2 12M20 30V17m-5 5 5-5 5 5"
          fill="none" stroke="white" strokeLinecap="round" strokeLinejoin="round" strokeWidth="3"
        />
      </svg>
      auto_backup
    </span>
  );
}
