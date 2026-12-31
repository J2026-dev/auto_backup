import type { FormEventHandler, ReactNode } from "react";
import { SheetContent, SheetDescription, SheetHeader, SheetTitle } from "@/components/ui/sheet";

interface SettingsFormProps {
  title: string;
  description: string;
  label: string;
  onSubmit: FormEventHandler<HTMLFormElement>;
  children: ReactNode;
  actions: ReactNode;
  error?: string;
  disabled?: boolean;
}

// Storage and policy drawers share the same scroll boundary. On short screens
// (including landscape phones) let the whole sheet scroll instead of pinning the actions.
export function SettingsForm({ title, description, label, onSubmit, children, actions, error, disabled }: SettingsFormProps) {
  return (
    <SheetContent className="grid h-dvh w-full grid-rows-[auto_minmax(0,1fr)] gap-0 overflow-y-auto border-0 bg-background p-0 sm:max-w-xl sm:rounded-l-3xl [@media(max-height:540px)]:block">
      <SheetHeader className="min-w-0 px-5 py-4 pr-14 text-left sm:px-6 sm:py-5 sm:pr-14">
        <SheetTitle className="text-xl font-semibold">{title}</SheetTitle>
        <SheetDescription className="text-sm leading-relaxed">{description}</SheetDescription>
      </SheetHeader>
      <form aria-label={label} onSubmit={onSubmit} className="grid min-h-0 min-w-0 grid-rows-[minmax(0,1fr)_auto] [@media(max-height:540px)]:block">
        <div className="min-h-0 min-w-0 overflow-y-auto overscroll-contain px-3 pb-4 sm:px-5 [@media(max-height:540px)]:overflow-visible">
          <fieldset disabled={disabled} className="min-w-0 space-y-3">
            {children}
          </fieldset>
        </div>
        <div className="min-w-0 space-y-2.5 rounded-t-3xl bg-card px-4 pt-4 pb-[max(1rem,env(safe-area-inset-bottom))] sm:px-6">
          {error && <p role="alert" className="max-h-24 overflow-auto text-sm leading-relaxed wrap-anywhere text-destructive">{error}</p>}
          {actions}
        </div>
      </form>
    </SheetContent>
  );
}

export function SettingsGroup({ title, children }: { title?: string; children: ReactNode }) {
  return (
    <section className="min-w-0 space-y-4 rounded-3xl bg-card p-4 sm:p-5">
      {title && <h3 className="text-base font-semibold">{title}</h3>}
      {children}
    </section>
  );
}
