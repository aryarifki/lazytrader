import { Icon } from "@iconify/react";
import DualAxisFlowChart from "@/components/ui/DualAxisFlowChart";
import type { TimelinePoint } from "./types";

interface ExodusChartProps {
  timeline: TimelinePoint[];
  isLoading: boolean;
  isNetOutflow: boolean;
  gradientOffset: number;
}

export default function ExodusChart({
  timeline,
  isLoading,
  isNetOutflow,
  gradientOffset,
}: ExodusChartProps) {
  return (
    <>
      <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2 text-xs text-[var(--md-sys-color-on-surface-variant)]">
        <div className="flex items-center gap-2">
          <Icon icon="ph:chart-line-up-duotone" width="16" className="text-[var(--md-sys-color-primary)]" />
          <span className="font-bold text-[var(--md-sys-color-on-surface)]">
            Dinamika Kapital Asing vs IHSG (45 Hari Terakhir)
          </span>
        </div>
        <div className="flex items-center gap-4 text-[11px] font-mono">
          <span className="inline-flex items-center gap-1.5">
            <span className="w-2.5 h-2.5 rounded-full bg-[#38bdf8]"></span>
            <span>IHSG Close (Kiri)</span>
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span className={`w-2.5 h-2.5 rounded-full ${isNetOutflow ? "bg-rose-500" : "bg-emerald-500"}`}></span>
            <span>Kumulatif Flow (Kanan)</span>
          </span>
        </div>
      </div>

      <div className="h-[280px] sm:h-[320px] w-full bg-[var(--md-sys-color-surface-container-low)] rounded-2xl p-3 border border-[var(--md-sys-color-outline-variant)]/50">
        {isLoading ? (
          <div className="h-full flex items-center justify-center text-xs font-mono text-[var(--md-sys-color-on-surface-variant)] animate-pulse">
            Memuat data radar historis...
          </div>
        ) : timeline.length === 0 ? (
          <div className="h-full flex items-center justify-center text-xs font-mono text-[var(--md-sys-color-on-surface-variant)]">
            Data historis tidak tersedia.
          </div>
        ) : (
          <DualAxisFlowChart
            data={timeline}
            priceKey="ihsg_close"
            priceLabel="IHSG Close"
            flowKey="cumulative_flow"
            dailyFlowKey="daily_flow"
            isNetOutflow={isNetOutflow}
            gradientOffset={gradientOffset}
          />
        )}
      </div>
    </>
  );
}
