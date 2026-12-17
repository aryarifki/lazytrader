import { Icon } from "@iconify/react";
import { bandarBadgeClass } from "../mmd/mmdBadges";
import type { IpoBandarmology, IpoAnalysisPeriod } from "./ipoTypes";

/**
 * Strip AI Score + Korelasi + badge utama hasil engine MM Detector.
 * Nilainya identik dengan yang dipakai aplikasi sumber (AI Score 0-98,
 * Korelasi skala -10..+10), karena dihitung oleh engine yang sama.
 */
export default function IpoAIScoreStrip({
  data,
  period,
}: {
  data: IpoBandarmology | null | undefined;
  period?: IpoAnalysisPeriod;
}) {
  if (!data) {
    return (
      <div className="rounded-2xl bg-[var(--md-sys-color-surface-container)] border border-dashed border-[var(--md-sys-color-outline-variant)] px-4 py-3 text-[11px] text-[var(--md-sys-color-on-surface-variant)]">
        AI Score &amp; AI Commentary belum tersedia untuk periode ini.
      </div>
    );
  }

  const score = data.ai_score ?? 0;
  const scoreTone =
    score >= 70
      ? "text-emerald-600 dark:text-emerald-400"
      : score >= 50
        ? "text-amber-600 dark:text-amber-400"
        : "text-rose-600 dark:text-rose-400";
  const korelasi = data.korelasi ?? 0;
  const comp = data.ai_score_components;

  return (
    <div className="rounded-2xl bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] p-3.5 shadow-2xs">
      <div className="flex flex-wrap items-center gap-3">
        <div className="flex items-center gap-2 min-w-[104px]">
          <div className="w-8 h-8 rounded-xl bg-[var(--md-sys-color-primary-container)] text-[var(--md-sys-color-on-primary-container)] flex items-center justify-center">
            <Icon icon="ph:brain-duotone" width="18" />
          </div>
          <div>
            <div className="text-[9px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)]">
              AI Score
            </div>
            <div className={`text-xl font-black leading-none font-mono-nums ${scoreTone}`}>{score}</div>
          </div>
        </div>

        <div className="h-8 w-px bg-[var(--md-sys-color-outline-variant)] hidden sm:block" />

        <div className="min-w-[86px]">
          <div className="text-[9px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)]">
            Korelasi
          </div>
          <div
            className={`text-sm font-extrabold font-mono-nums ${
              korelasi >= 0 ? "text-emerald-600 dark:text-emerald-400" : "text-rose-600 dark:text-rose-400"
            }`}
          >
            {korelasi > 0 ? `+${korelasi}` : korelasi}
          </div>
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <span className={`${bandarBadgeClass(data.resume?.cls)} text-[10px] py-0.5 px-2`}>
            {data.resume?.label || "—"}
          </span>
          <span className={`${bandarBadgeClass(data.bandar_action?.cls)} text-[10px] py-0.5 px-2`}>
            {data.bandar_action?.label || "—"}
          </span>
          <span className={`${bandarBadgeClass(data.retail_action?.cls)} text-[10px] py-0.5 px-2`}>
            Retail: {data.retail_action?.label || "—"}
          </span>
        </div>

        <div className="ml-auto flex flex-wrap items-center gap-2 text-[10px] font-mono text-[var(--md-sys-color-on-surface-variant)]">
          <span>
            {(period?.start || data.date_from) ?? "—"} ~ {(period?.end || data.date_to) ?? "—"}
          </span>
          <span className="px-1.5 py-0.5 rounded bg-[var(--md-sys-color-surface-container-high)] border border-[var(--md-sys-color-outline-variant)]">
            {data.total_days} hari bursa
          </span>
        </div>
      </div>

      {comp ? (
        <details className="mt-2 group">
          <summary className="text-[10px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)] cursor-pointer select-none hover:text-[var(--md-sys-color-primary)]">
            Komponen AI Score (C1–C10 + faktor)
          </summary>
          <div className="mt-2 grid grid-cols-2 sm:grid-cols-4 lg:grid-cols-7 gap-1.5 text-[10px] font-mono-nums">
            {[
              ["C1 Nilai Trans", comp.c1],
              ["C2 Chg 10D", comp.c2],
              ["C3 Weekly", comp.c3],
              ["C4 Group Avg", comp.c4],
              ["C5 Resume Daily", comp.c5],
              ["C6 Resume−Chg", comp.c6],
              ["C7 Chg 2D", comp.c7],
              ["C8 Candle Dir", comp.c8],
              ["C9 Monthly", comp.c9],
              ["C10 Volatility", comp.c10],
              ["Korelasi", comp.c_corr],
              ["Mark Up/Down", comp.c_mark],
              ["Resume 30D", comp.c_daily30],
              ["Sideways", comp.c_sideways],
              ["Total Raw", comp.total_raw],
              ["Total ×1.5", comp.total_scaled],
            ].map(([label, val]) => (
              <div
                key={String(label)}
                className="rounded-lg border border-[var(--md-sys-color-outline-variant)]/60 bg-[var(--md-sys-color-surface-container-low)] px-1.5 py-1"
              >
                <div className="text-[8.5px] text-[var(--md-sys-color-on-surface-variant)] leading-tight">
                  {label}
                </div>
                <div className="font-bold text-[var(--md-sys-color-on-surface)]">{String(val ?? "—")}</div>
              </div>
            ))}
          </div>
        </details>
      ) : null}
    </div>
  );
}