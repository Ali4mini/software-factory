import {
  runStatusBadgeClasses,
  runStatusDotClass,
  runStatusLabel,
} from "../utils/format";

export interface StatusPillProps {
  status: string;
  label?: string;
  size?: "sm" | "md";
}

export function StatusPill({ status, label, size = "sm" }: StatusPillProps) {
  const displayLabel = label ?? runStatusLabel(status);
  const padding =
    size === "md" ? "px-2.5 py-1 text-xs" : "px-2 py-0.5 text-[11px]";

  return (
    <span
      className={`inline-flex items-center gap-1.5 whitespace-nowrap rounded-full border font-mono font-medium leading-none ${padding} ${runStatusBadgeClasses(status)}`}
    >
      <span className={`h-1.5 w-1.5 shrink-0 rounded-full ${runStatusDotClass(status)}`} />
      <span>{displayLabel}</span>
    </span>
  );
}
