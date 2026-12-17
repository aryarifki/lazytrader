import { Icon } from "@iconify/react";
import { bandarBadgeClass } from "../mmd/mmdBadges";
import type { IpoBandarmology } from "./ipoTypes";

export interface IpoQuickRange {
  id: number;
  from: string;
  to: string;
  loading: boolean;
  analysis?: IpoBandarmology | null;
}

/** RESUME_ABBR (L7089–L7100). */
const RESUME_ABBR: Record<string, string> = {
  "Massive Acc": "MA",
  "Big Acc": "BA",
  "Normal Acc": "NA",
  "Small Acc": "SA",
  Undetected: "U",
  "Small Dist": "SD",
  "Normal Dist": "ND",
  "Big Dist": "BD",
  "Massive Dist": "MD",
};

/** RETAIL_ACTION_ABBR (L7089–L7100). */
const RETAIL_ACTION_ABBR: Record<string, string> = {
  "Massive Buy": "MB",
  "Big Buy": "BB",
  "Normal Buy": "NB",
  "Small Buy": "SB",
  "Do Nothing": "N",
  "Small Sell": "SS",
  "Normal Sell": "NS",
  "Big Sell": "BS",
  "Massive Sell": "MS",
};

const QM_MONTH_SHORT = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];

/** qmFmtPeriodShort (L6033–L6041). */
export function fmtPeriodShort(from: string, to: string): string {
  const a = new Date(from);
  const b = new Date(to);
  if (Number.isNaN(a.getTime()) || Number.isNaN(b.getTime())) return "-";
  const da = a.getDate();
  const ma = a.getMonth();
  const db = b.getDate();
  const mb = b.getMonth();
  if (a.getFullYear() === b.getFullYear() && ma === mb && da === db) return `${da} ${QM_MONTH_SHORT[ma]}`;
  if (ma === mb) return `${da}-${db} ${QM_MONTH_SHORT[ma]}`;
  return `${da} ${QM_MONTH_SHORT[ma]}-${db} ${QM_MONTH_SHORT[mb]}`;
}

function narrowBadge(label: string | undefined, cls: string | undefined, abbrMap: Record<string, string>) {
  const key = label || "";
  let abbr = abbrMap[key];
  if (abbr === undefined && cls === "undetected") abbr = "N";
  if (abbr === undefined && key === "Do Nothing") abbr = "N";
  return (
    <span className={`${bandarBadgeClass(cls)} text-[9px] px-1.5 py-0.5 min-w-[22px]`} title={key}>
      {abbr ?? "?"}
    </span>
  );
}

/**
 * Quick Mode multi-rentang (v100): setiap rentang yang dipilih dengan klik 2
 * candle muncul sebagai satu baris ringkasan. Kolom mengikuti sumber:
 * No (hapus) · Result · Periode · Change · Buyer x Seller · Broker Pengendali ·
 * Retail Action.
 */
export default function IpoQuickModeCard({
  ranges,
  maxRanges = 10,
  onDelete,
  onOpenClassic,
  onClear,
}: {
  ranges: IpoQuickRange[];
  maxRanges?: number;
  onDelete: (id: number) => void;
  onOpenClassic: (id: number) => void;
  onClear: () => void;
}) {
  const sorted = [...ranges].sort((a, b) => (a.from < b.from ? -1 : a.from > b.from ? 1 : 0));

  return (
    <div className="rounded-2xl bg-[var(--md-sys-color-surface-container)] border border-amber-500/60 dark:border-[#FFC24D] p-3.5 space-y-2 shadow-sm">
      <div className="flex items-center justify-between gap-2 pb-1.5 border-b border-[var(--md-sys-color-outline-variant)]">
        <span className="text-xs font-bold text-amber-700 dark:text-[#FFC24D] tracking-wide flex items-center gap-1.5">
          <Icon icon="ph:lightning-duotone" width="16" />
          QUICK MODE — RINGKASAN PERIODE
        </span>
        <div className="flex items-center gap-2">
          <span className="text-[10px] font-mono text-[var(--md-sys-color-on-surface)]">
            {ranges.length}/{maxRanges} PERIODE
          </span>
          {ranges.length > 0 && (
            <button
              type="button"
              onClick={onClear}
              className="px-2 py-0.5 rounded-md text-[10px] font-bold border border-[var(--md-sys-color-outline-variant)] text-[var(--md-sys-color-on-surface-variant)] hover:text-rose-600 hover:border-rose-500/50 transition cursor-pointer"
            >
              Kosongkan
            </button>
          )}
        </div>
      </div>

      <div className="overflow-x-auto">
        <table className="w-full text-left text-xs font-mono-nums">
          <thead>
            <tr className="text-[10px] text-[var(--md-sys-color-on-surface-variant)] border-b border-[var(--md-sys-color-outline-variant)]">
              <th className="py-1.5 px-1 text-center">No</th>
              <th className="py-1.5 px-2">Result</th>
              <th className="py-1.5 px-2">Periode</th>
              <th className="py-1.5 px-2 text-right">Change</th>
              <th className="py-1.5 px-2 text-center">Buyer x Seller</th>
              <th className="py-1.5 px-2 text-center">Broker Pengendali</th>
              <th className="py-1.5 px-2 text-center">Retail Action</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--md-sys-color-outline-variant)]/40">
            {sorted.length === 0 ? (
              <tr>
                <td colSpan={7} className="py-4 text-center text-[10px] text-[var(--md-sys-color-on-surface-variant)]">
                  KLIK 2 CANDLE DI CHART UNTUK MENAMBAH PERIODE
                </td>
              </tr>
            ) : (
              sorted.map((r, idx) => {
                const a = r.analysis;
                const chg = a?.price_change;
                return (
                  <tr key={r.id} className="hover:bg-[var(--md-sys-color-surface-container-high)]/60">
                    <td className="py-1.5 px-1 text-center">
                      <div className="flex items-center justify-center gap-1">
                        <span className="font-bold text-[var(--md-sys-color-outline)]">{idx + 1}</span>
                        <button
                          type="button"
                          onClick={() => onDelete(r.id)}
                          title="Hapus periode"
                          className="text-[10px] leading-none text-rose-500 hover:text-rose-700 cursor-pointer"
                        >
                          ✕
                        </button>
                      </div>
                    </td>
                    <td className="py-1.5 px-2">
                      {r.loading ? (
                        <span className="text-[10px] text-[var(--md-sys-color-on-surface-variant)]">…</span>
                      ) : (
                        <button
                          type="button"
                          onClick={() => onOpenClassic(r.id)}
                          title="Buka periode ini di Classic Mode"
                          className={`${bandarBadgeClass(a?.resume?.cls)} text-[10px] py-0.5 px-2 min-w-[75px] cursor-pointer hover:brightness-110`}
                        >
                          {a?.resume?.label || "—"}
                        </button>
                      )}
                    </td>
                    <td className="py-1.5 px-2 font-bold text-[var(--md-sys-color-on-surface)]">
                      <div>{fmtPeriodShort(r.from, r.to)}</div>
                      <div className="text-[9px] font-normal text-[var(--md-sys-color-on-surface-variant)]">
                        {r.from} ~ {r.to}
                      </div>
                    </td>
                    <td
                      className={`py-1.5 px-2 text-right font-bold ${
                        chg == null
                          ? "text-[var(--md-sys-color-on-surface-variant)]"
                          : chg >= 0
                            ? "text-[var(--color-positive)]"
                            : "text-[var(--color-negative)]"
                      }`}
                    >
                      {chg == null ? "N/A" : `${chg > 0 ? "+" : ""}${chg.toFixed(2)}%`}
                    </td>
                    <td className="py-1.5 px-2 text-center">
                      {r.loading ? "…" : narrowBadge(a?.bandar_action?.label, a?.bandar_action?.cls, RESUME_ABBR)}
                    </td>
                    <td className="py-1.5 px-2 text-center">
                      {r.loading
                        ? "…"
                        : narrowBadge(
                            a?.pengendali_stats?.action?.label,
                            a?.pengendali_stats?.action?.cls,
                            RESUME_ABBR
                          )}
                    </td>
                    <td className="py-1.5 px-2 text-center">
                      {r.loading ? "…" : narrowBadge(a?.retail_action?.label, a?.retail_action?.cls, RETAIL_ACTION_ABBR)}
                    </td>
                  </tr>
                );
              })
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
}