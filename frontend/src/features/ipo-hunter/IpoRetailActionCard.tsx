import type { IpoRetailActionCard as IpoRetailActionCardData } from "./ipoTypes";
import { fmtLot, fmtPct, fmtSignedLot, retailBadgeClass } from "./ipoFormat";

export default function IpoRetailActionCard({
  raCard,
  autoRetail,
  onToggleAutoRetail,
  retailOverride,
  onRetailOverrideChange,
}: {
  raCard?: IpoRetailActionCardData | null;
  autoRetail: boolean;
  onToggleAutoRetail: () => void;
  retailOverride: string;
  onRetailOverrideChange: (val: string) => void;
}) {
  if (!raCard) return null;

  return (
    <div className="rounded-2xl bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] p-4 shadow-sm space-y-3">
      <div className="flex items-center justify-between">
        <h3 className="text-xs font-extrabold uppercase tracking-wider">RETAIL ACTION</h3>
        <div className="flex items-center gap-2">
          <span
            className={`text-xs font-mono-nums font-bold ${
              (raCard.retail_ratio ?? 0) < 0
                ? "text-rose-600 dark:text-rose-400"
                : "text-emerald-600 dark:text-emerald-400"
            }`}
          >
            {fmtPct(raCard.retail_ratio)}
          </span>
          <span
            className={`px-2 py-0.5 rounded-md text-[10.5px] font-bold border ${retailBadgeClass(
              raCard.retail_action?.cls
            )}`}
          >
            {raCard.retail_action?.label || "—"}
          </span>
        </div>
      </div>

      {/* Retail Dipakai Bandar status strip */}
      <div className="flex flex-wrap items-center justify-between gap-2 p-2.5 rounded-xl bg-[var(--md-sys-color-surface-container-high)]/60 border border-[var(--md-sys-color-outline-variant)]/50 text-xs">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-[10.5px] font-bold uppercase text-[var(--md-sys-color-on-surface-variant)]">
            Ritel Dipakai Bandar:
          </span>
          {raCard.retail_bandar_auto_result ? (
            <button
              type="button"
              onClick={onToggleAutoRetail}
              className={`px-2 py-0.5 rounded text-[10px] font-bold border cursor-pointer transition ${
                autoRetail
                  ? "bg-amber-500/20 text-amber-700 dark:text-amber-300 border-amber-500/40"
                  : "bg-[var(--md-sys-color-surface-container-highest)] text-[var(--md-sys-color-on-surface-variant)] border-[var(--md-sys-color-outline-variant)] opacity-70"
              }`}
              title="Klik untuk toggle deteksi otomatis"
            >
              Auto: {raCard.retail_bandar_auto_result} ({autoRetail ? "ON" : "OFF"})
            </button>
          ) : (
            <span className="text-[11px] font-semibold text-[var(--md-sys-color-on-surface-variant)]">
              Auto: Tidak terdeteksi
            </span>
          )}
          {retailOverride && (
            <span className="inline-flex items-center gap-1 px-2 py-0.5 rounded text-[10px] font-bold bg-amber-500/20 text-amber-700 dark:text-amber-300 border border-amber-500/40">
              Manual: {retailOverride}
              <button
                type="button"
                onClick={() => onRetailOverrideChange("")}
                className="ml-0.5 underline hover:opacity-80 cursor-pointer"
                title="Hapus pilihan manual"
              >
                Reset
              </button>
            </span>
          )}
        </div>
        <span className="text-[10px] text-[var(--md-sys-color-on-surface-variant)]">
          Klik badge di baris untuk toggle Bandar
        </span>
      </div>

      <div className="grid grid-cols-[minmax(112px,1.25fr)_70px_54px_70px_1fr] text-[10px] font-bold uppercase text-[var(--md-sys-color-on-surface-variant)] pb-1 border-b border-[var(--md-sys-color-outline-variant)]/50">
        <span>Broker</span>
        <span className="text-right">Net</span>
        <span className="text-right">%Net</span>
        <span className="text-right">Trans</span>
        <span className="text-right">%Trans</span>
      </div>
      <div className="divide-y divide-[var(--md-sys-color-outline-variant)]/30 text-xs font-mono-nums">
        {raCard.rows.map((r) => (
          <div
            key={r.broker}
            className={`group grid grid-cols-[minmax(112px,1.25fr)_70px_54px_70px_1fr] items-center py-1 ${
              r.is_active_bandar ? "opacity-55" : ""
            }`}
          >
            <div className="flex items-center gap-1.5 min-w-0">
              <span className="font-bold">
                {r.broker}
                {r.is_active_bandar && <span className="ml-0.5 text-[9px] text-amber-500">★</span>}
              </span>
              {r.is_auto_bandar ? (
                <button
                  type="button"
                  onClick={onToggleAutoRetail}
                  title={autoRetail ? "Nonaktifkan Bandar otomatis" : "Aktifkan Bandar otomatis"}
                  className={`px-1.5 py-0.5 rounded text-[9px] font-bold border transition cursor-pointer whitespace-nowrap ${
                    autoRetail
                      ? "bg-amber-500/20 text-amber-700 dark:text-amber-300 border-amber-500/40"
                      : "bg-[var(--md-sys-color-surface-container-highest)] text-[var(--md-sys-color-on-surface-variant)] border-[var(--md-sys-color-outline-variant)] opacity-65 line-through"
                  }`}
                >
                  {autoRetail ? "Bandar · Auto" : "Bandar · Off"}
                </button>
              ) : retailOverride === r.broker ? (
                <button
                  type="button"
                  onClick={() => onRetailOverrideChange("")}
                  title="Hapus tanda Bandar manual"
                  className="px-1.5 py-0.5 rounded text-[9px] font-bold border bg-amber-500/20 text-amber-700 dark:text-amber-300 border-amber-500/40 transition cursor-pointer whitespace-nowrap"
                >
                  Bandar ✕
                </button>
              ) : (
                <button
                  type="button"
                  onClick={() => onRetailOverrideChange(r.broker)}
                  title={`Tandai ${r.broker} sebagai Bandar manual`}
                  className="px-1.5 py-0.5 rounded text-[9px] font-semibold border border-dashed border-[var(--md-sys-color-outline-variant)] text-[var(--md-sys-color-on-surface-variant)] opacity-50 group-hover:opacity-100 hover:border-amber-500/50 hover:text-amber-600 dark:hover:text-amber-400 transition cursor-pointer whitespace-nowrap"
                >
                  + Bandar
                </button>
              )}
            </div>
            <span
              className={`text-right ${
                r.net >= 0 ? "text-emerald-600 dark:text-emerald-400" : "text-rose-600 dark:text-rose-400"
              }`}
            >
              {fmtSignedLot(r.net)}
            </span>
            <span
              className={`text-right ${
                (r.pct_net ?? 0) >= 0 ? "text-emerald-600 dark:text-emerald-400" : "text-rose-600 dark:text-rose-400"
              }`}
            >
              {fmtPct(r.pct_net)}
            </span>
            <span className="text-right">{fmtLot(r.trans)}</span>
            <span className="text-right">{r.pct_trans != null ? `${r.pct_trans.toFixed(1)}%` : "—"}</span>
          </div>
        ))}
      </div>
    </div>
  );
}
