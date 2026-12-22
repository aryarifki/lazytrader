import { Icon } from "@iconify/react";
import DualAxisFlowChart from "@/components/ui/DualAxisFlowChart";
import type { SectorHistoryPoint } from "./sectorTypes";

interface SectorHistoryChartProps {
  sectorCode: string;
  historyTimeline: SectorHistoryPoint[];
  isHistoryLoading: boolean;
  isNetOutflow: boolean;
  gradientOffset: number;
}

export default function SectorHistoryChart({
  sectorCode,
  historyTimeline,
  isHistoryLoading,
  isNetOutflow,
  gradientOffset,
}: SectorHistoryChartProps) {
  return (
    <div className="space-y-2">
      <div className="flex flex-col sm:flex-row sm:items-center justify-between text-xs gap-2">
        <span className="font-semibold text-[var(--md-sys-color-on-surface)] flex items-center gap-1.5">
          <Icon icon="ph:chart-line-up-bold" width="16" className="text-[var(--md-sys-color-primary)]" />
          Dinamika Indeks Sektor vs Aliran Modal Asing Kumulatif (30 Hari)
        </span>
        <div className="flex items-center gap-3 text-[11px] font-mono">
          <span className="inline-flex items-center gap-1.5">
            <span className="w-2.5 h-2.5 rounded-full bg-[#38bdf8]"></span>
            <span>Close Indeks (Kiri)</span>
          </span>
          <span className="inline-flex items-center gap-1.5">
            <span
              className={`w-2.5 h-2.5 rounded-full ${isNetOutflow ? "bg-rose-500" : "bg-emerald-500"}`}
            ></span>
            <span>Kumulatif Net Foreign (Kanan)</span>
          </span>
        </div>
      </div>

      <div className="h-[260px] sm:h-[300px] w-full bg-[var(--md-sys-color-surface-container-low)] rounded-2xl p-3 border border-[var(--md-sys-color-outline-variant)]/60">
        {isHistoryLoading ? (
          <div className="h-full flex items-center justify-center text-xs font-mono text-[var(--md-sys-color-on-surface-variant)] animate-pulse gap-2">
            <Icon icon="ph:spinner-gap-bold" className="animate-spin text-[var(--md-sys-color-primary)]" width="16" />
            <span>Memuat dinamika arus asing sektor...</span>
          </div>
        ) : historyTimeline.length === 0 ? (
          <div className="h-full flex items-center justify-center text-xs font-mono text-[var(--md-sys-color-on-surface-variant)]">
            Data historis sektor tidak tersedia.
          </div>
        ) : (
          <DualAxisFlowChart
            key={sectorCode}
            data={historyTimeline}
            priceKey="close"
            priceLabel="Close Indeks"
            flowKey="cumulative_foreign_flow"
            dailyFlowKey="foreign_net"
            isNetOutflow={isNetOutflow}
            gradientOffset={gradientOffset}
          />
        )}
      </div>
    </div>
  );
}
