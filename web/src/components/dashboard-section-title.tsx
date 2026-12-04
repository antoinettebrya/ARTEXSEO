import type { ElementType, ReactNode } from "react";

export function DashboardSectionTitle({ icon: Icon, children, sub }: {
  icon: ElementType;
  children: ReactNode;
  sub?: ReactNode;
}) {
  return (
    <div className="mb-3 flex items-center justify-between">
      <div className="flex items-center gap-1.5 text-xs font-semibold">
        <Icon className="size-3.5 text-muted-foreground" aria-hidden="true" />
        {children}
      </div>
      {sub && <span className="text-[10px] text-muted-foreground">{sub}</span>}
    </div>
  );
}
