import { Icon } from "@iconify/react";
import type { IpoBandarmology, IpoT5Meta } from "./ipoTypes";

const rupiahLot = (v: number) =>
  Number(v || 0).toLocaleString("id-ID", { maximumFractionDigits: 0 });

const fmtM = (v: number) => Number(v || 0).toLocaleString("id-ID", { maximumFractionDigits: 2 });

const actionTone = (action?: string | null) => {
  const a = (action || "").toUpperCase();
  if (a.includes("BUY") || a.includes("BELI")) return "text-emerald-600 dark:text-emerald-400";
  if (a.includes("SELL") || a.includes("JUAL")) return "text-rose-600 dark:text-rose-400";
  return "text-[var(--md-sys-color-on-surface-variant)]";
};

/**
 * Card Big Player: rangkuman naratif + tabel transaksi T5 (KSEI major holder).
 * Header tabel memakai label bulan dinamis v101d (mis. "September - Oktober 2026").
 */
export default function IpoBigPlayerCard({
  data,
  t5meta,
}: {
  data: IpoBandarmology | null | undefined;
  t5meta?: IpoT5Meta;
}) {
  const summary = data?.big_player_summary || [];
  const rows = data?.t5_records || [];
  const monthShort = t5meta?.month_short || "";
  const monthLabel = t5meta?.month_label || "";

  return (
    <div className="rounded-2xl bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] p-3.5 space-y-2.5">
      <div className="flex items-center justify-between gap-2 pb-1.5 border-b border-[var(--md-sys-color-outline-variant)]/60">
        <span className="text-xs font-bold text-[var(--md-sys-color-on-surface)] flex items-center gap-1.5">
          <Icon icon="ph:crown-duotone" width="15" className="text-amber-600 dark:text-amber-400" />
          Big Player &amp; Transaksi T5
        </span>
        <span className="text-[9px] font-mono text-[var(--md-sys-color-on-surface-variant)]">
          {rows.length} transaksi {monthLabel ? `· ${monthLabel}` : ""}
        </span>
      </div>

      {summary.length > 0 ? (
        <ul className="space-y-1">
          {summary.map((s, i) => (
            <li
              key={i}
              className="text-[11px] leading-relaxed text-[var(--md-sys-color-on-surface-variant)] flex gap-1.5"
            >
              <span className="text-[var(--md-sys-color-primary)] font-bold">•</span>
              <span>{s}</span>
            </li>
          ))}
        </ul>
      ) : (
        <div className="text-[11px] text-[var(--md-sys-color-on-surface-variant)]">
          Tidak ada pergerakan Big Player yang menonjol pada periode ini.
        </div>
      )}

      <div className="overflow-x-auto">
        <table className="w-full text-left text-[11px] font-mono-nums">
          <thead>
            <tr className="text-[9px] uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)] border-b border-[var(--md-sys-color-outline-variant)]/60">
              <th className="py-1 pr-2">Tanggal</th>
              <th className="py-1 pr-2">Investor</th>
              <th className="py-1 pr-2">Broker</th>
              <th className="py-1 pr-2">Aksi</th>
              <th className="py-1 pr-2 text-right">Lot{monthShort ? ` ${monthShort}` : ""}</th>
              <th className="py-1 pr-2 text-right">Nilai (M)</th>
              <th className="py-1 pr-2 text-right">Harga</th>
              <th className="py-1 text-right">%</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-[var(--md-sys-color-outline-variant)]/30">
            {rows.length === 0 ? (
              <tr>
                <td colSpan={8} className="py-3 text-center text-[10px] text-[var(--md-sys-color-on-surface-variant)]">
                  Belum ada data T5 untuk emiten ini.
                </td>
              </tr>
            ) : (
              rows.slice(0, 20).map((r, i) => (
                <tr key={`${r.date}-${r.investor}-${i}`} className="hover:bg-[var(--md-sys-color-surface-container-high)]/60">
                  <td className="py-1 pr-2 whitespace-nowrap">{r.date}</td>
                  <td className="py-1 pr-2 max-w-[140px] truncate" title={r.investor || ""}>
                    {r.investor || "—"}
                  </td>
                  <td className="py-1 pr-2 font-bold">{r.broker || "—"}</td>
                  <td className={`py-1 pr-2 font-bold ${actionTone(r.action)}`}>{r.action || "—"}</td>
                  <td className="py-1 pr-2 text-right">{rupiahLot(r.lot)}</td>
                  <td className="py-1 pr-2 text-right">{fmtM(r.value_m)}</td>
                  <td className="py-1 pr-2 text-right">{rupiahLot(r.price)}</td>
                  <td
                    className={`py-1 text-right ${
                      (r.pct || 0) >= 0
                        ? "text-emerald-600 dark:text-emerald-400"
                        : "text-rose-600 dark:text-rose-400"
                    }`}
                  >
                    {(r.pct || 0) > 0 ? `+${fmtM(r.pct)}` : fmtM(r.pct)}
                  </td>
                </tr>
              ))
            )}
          </tbody>
        </table>
      </div>
    </div>
  );
}