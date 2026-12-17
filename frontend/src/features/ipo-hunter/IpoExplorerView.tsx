import { useEffect, useMemo, useState } from "react";
import { Icon } from "@iconify/react";
import { getIpoExplorerCriteria, scanIpoExplorer } from "@/lib/api/terminal";
import { bandarBadgeClass } from "../mmd/mmdBadges";
import type {
  IpoApiResponse,
  IpoExplorerCategory,
  IpoExplorerCriteriaData,
  IpoExplorerData,
  IpoExplorerRow,
  IpoMeta,
} from "./ipoTypes";

const CATEGORY_TABS: { id: IpoExplorerCategory; label: string; icon: string }[] = [
  { id: "normal", label: "Normal", icon: "ph:funnel-duotone" },
  { id: "advanced", label: "Advanced", icon: "ph:magic-wand-duotone" },
  { id: "bigPlayer", label: "Big Player", icon: "ph:crown-duotone" },
];

export default function IpoExplorerView({
  meta,
  onOpenTicker,
}: {
  meta: IpoMeta | null;
  onOpenTicker: (ticker: string) => void;
}) {
  const [criteriaMeta, setCriteriaMeta] = useState<IpoExplorerCriteriaData | null>(null);
  const [category, setCategory] = useState<IpoExplorerCategory>("normal");

  const [normalCriteria, setNormalCriteria] = useState<string>("resume");
  const [group, setGroup] = useState<string>("Akumulasi");
  const [advCriteria, setAdvCriteria] = useState<string>("sidewaysAkumulasi");
  const [bucket, setBucket] = useState<string>("");
  const [priceMoves, setPriceMoves] = useState<string[]>(["naik", "sideways", "turun"]);

  const [lo, setLo] = useState<string>("");
  const [hi, setHi] = useState<string>("");
  const [loading, setLoading] = useState<boolean>(false);
  const [error, setError] = useState<string>("");
  const [result, setResult] = useState<IpoExplorerData | null>(null);

  useEffect(() => {
    getIpoExplorerCriteria<IpoApiResponse<IpoExplorerCriteriaData>>()
      .then((res) => setCriteriaMeta(res.data))
      .catch(() => setCriteriaMeta(null));
  }, []);

  useEffect(() => {
    if (!meta) return;
    setHi((prev) => prev || meta.latest_date || "");
    const ds = meta.available_dates || [];
    if (ds.length) setLo((prev) => prev || ds[Math.max(0, ds.length - 5)]);
  }, [meta]);

  // Grup default mengikuti kriteria Normal yang dipilih.
  const activeNormal = useMemo(
    () => criteriaMeta?.normal.find((c) => c.key === normalCriteria) || null,
    [criteriaMeta, normalCriteria]
  );
  useEffect(() => {
    if (activeNormal?.groups?.length) {
      setGroup((prev) => (activeNormal.groups.some((g) => g.value === prev) ? prev : activeNormal.groups[0].value));
    }
  }, [activeNormal]);

  const bucketOptions = category === "advanced" ? criteriaMeta?.buckets.advanced : criteriaMeta?.buckets.normal;

  const runScan = () => {
    setLoading(true);
    setError("");
    scanIpoExplorer<IpoApiResponse<IpoExplorerData>>({
      category,
      criteria: category === "advanced" ? advCriteria : category === "normal" ? normalCriteria : undefined,
      group: category === "normal" ? group : undefined,
      bucket: category === "bigPlayer" ? undefined : bucket || undefined,
      price_move: category === "normal" ? priceMoves : undefined,
      lo: lo || undefined,
      hi: hi || undefined,
    })
      .then((res) => setResult(res.data))
      .catch((err: unknown) => setError(err instanceof Error ? err.message : "Gagal menjalankan scan"))
      .finally(() => setLoading(false));
  };

  // Scan otomatis sekali saat metadata kriteria siap.
  useEffect(() => {
    if (!criteriaMeta) return;
    if (result || loading) return;
    runScan();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [criteriaMeta]);

  const togglePriceMove = (v: string) => {
    setPriceMoves((prev) => (prev.includes(v) ? prev.filter((x) => x !== v) : [...prev, v]));
  };

  const advSelected = criteriaMeta?.advanced.find((c) => c.key === advCriteria);

  return (
    <div className="space-y-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="inline-flex rounded-xl bg-[var(--md-sys-color-surface-container)] p-1 border border-[var(--md-sys-color-outline-variant)]">
          {CATEGORY_TABS.map((t) => (
            <button
              key={t.id}
              type="button"
              onClick={() => {
                setCategory(t.id);
                setResult(null);
              }}
              className={`flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-xs font-bold transition cursor-pointer ${
                category === t.id
                  ? "bg-[var(--md-sys-color-primary)] text-[var(--md-sys-color-on-primary)] shadow-xs"
                  : "text-[var(--md-sys-color-on-surface-variant)] hover:text-[var(--md-sys-color-on-surface)]"
              }`}
            >
              <Icon icon={t.icon} width="15" />
              {t.label}
            </button>
          ))}
        </div>
        <button
          type="button"
          onClick={runScan}
          disabled={loading}
          className="flex items-center gap-1.5 px-3 py-1.5 rounded-xl text-xs font-bold bg-[var(--md-sys-color-primary)] text-[var(--md-sys-color-on-primary)] hover:opacity-90 disabled:opacity-50 transition cursor-pointer"
        >
          <Icon icon={loading ? "ph:spinner-gap-duotone" : "ph:play-duotone"} width="15" className={loading ? "animate-spin" : ""} />
          {loading ? "MENGHITUNG…" : "SCAN"}
        </button>
      </div>

      {/* Filter */}
      <div className="rounded-2xl bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] p-3 space-y-2.5">
        <div className="grid grid-cols-1 md:grid-cols-3 gap-2">
          {category === "normal" && (
            <label className="block">
              <span className="text-[10px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)]">
                Kriteria
              </span>
              <select
                value={normalCriteria}
                onChange={(e) => setNormalCriteria(e.target.value)}
                className="mt-0.5 w-full rounded-lg bg-[var(--md-sys-color-surface-container-high)] border border-[var(--md-sys-color-outline-variant)] px-2 py-1.5 text-xs font-bold text-[var(--md-sys-color-on-surface)]"
              >
                {(criteriaMeta?.normal || []).map((c) => (
                  <option key={c.key} value={c.key}>
                    {c.label}
                  </option>
                ))}
              </select>
            </label>
          )}

          {category === "advanced" && (
            <label className="block md:col-span-2">
              <span className="text-[10px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)]">
                Kriteria Advanced ({criteriaMeta?.advanced.length ?? 0})
              </span>
              <select
                value={advCriteria}
                onChange={(e) => setAdvCriteria(e.target.value)}
                className="mt-0.5 w-full rounded-lg bg-[var(--md-sys-color-surface-container-high)] border border-[var(--md-sys-color-outline-variant)] px-2 py-1.5 text-xs font-bold text-[var(--md-sys-color-on-surface)]"
              >
                {(criteriaMeta?.advanced || []).map((c) => (
                  <option key={c.key} value={c.key}>
                    {c.label}
                  </option>
                ))}
              </select>
              {advSelected ? (
                <span className="mt-1 block text-[10px] text-[var(--md-sys-color-on-surface-variant)]">
                  {advSelected.description}
                  {advSelected.fixed_window
                    ? ` · window tetap ${advSelected.n} hari terakhir per emiten`
                    : " · memakai rentang tanggal"}
                </span>
              ) : null}
            </label>
          )}

          <label className="block">
            <span className="text-[10px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)]">
              Dari Tanggal
            </span>
            <select
              value={lo}
              onChange={(e) => setLo(e.target.value)}
              className="mt-0.5 w-full rounded-lg bg-[var(--md-sys-color-surface-container-high)] border border-[var(--md-sys-color-outline-variant)] px-2 py-1.5 text-xs font-mono"
            >
              <option value="">—</option>
              {(meta?.available_dates || []).slice().reverse().map((d) => (
                <option key={d} value={d}>
                  {d}
                </option>
              ))}
            </select>
          </label>

          <label className="block">
            <span className="text-[10px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)]">
              Sampai Tanggal
            </span>
            <select
              value={hi}
              onChange={(e) => setHi(e.target.value)}
              className="mt-0.5 w-full rounded-lg bg-[var(--md-sys-color-surface-container-high)] border border-[var(--md-sys-color-outline-variant)] px-2 py-1.5 text-xs font-mono"
            >
              <option value="">—</option>
              {(meta?.available_dates || []).slice().reverse().map((d) => (
                <option key={d} value={d}>
                  {d}
                </option>
              ))}
            </select>
          </label>
        </div>

        {category !== "bigPlayer" && (
          <div className="grid grid-cols-1 md:grid-cols-2 gap-2 pt-1.5 border-t border-[var(--md-sys-color-outline-variant)]/50">
            {category === "normal" ? (
              <div>
                <div className="text-[10px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)] mb-1">
                  Action
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {(activeNormal?.groups || []).map((g) => (
                    <button
                      key={g.value}
                      type="button"
                      onClick={() => setGroup(g.value)}
                      title={g.label}
                      className={`px-2 py-1 rounded-lg text-[10px] font-bold border transition cursor-pointer ${
                        group === g.value
                          ? "bg-[var(--md-sys-color-primary)] text-[var(--md-sys-color-on-primary)] border-transparent"
                          : "border-[var(--md-sys-color-outline-variant)] text-[var(--md-sys-color-on-surface-variant)] hover:text-[var(--md-sys-color-on-surface)]"
                      }`}
                    >
                      {g.value}
                    </button>
                  ))}
                </div>
              </div>
            ) : null}

            <div>
              <div className="text-[10px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)] mb-1">
                Rata-rata Transaksi Harian
              </div>
              <div className="flex flex-wrap gap-1.5">
                <button
                  type="button"
                  onClick={() => setBucket("")}
                  className={`px-2 py-1 rounded-lg text-[10px] font-bold border transition cursor-pointer ${
                    bucket === ""
                      ? "bg-[var(--md-sys-color-primary)] text-[var(--md-sys-color-on-primary)] border-transparent"
                      : "border-[var(--md-sys-color-outline-variant)] text-[var(--md-sys-color-on-surface-variant)]"
                  }`}
                >
                  Semua
                </button>
                {(bucketOptions || []).map((b) => (
                  <button
                    key={b.value}
                    type="button"
                    onClick={() => setBucket(b.value)}
                    className={`px-2 py-1 rounded-lg text-[10px] font-bold border transition cursor-pointer ${
                      bucket === b.value
                        ? "bg-[var(--md-sys-color-primary)] text-[var(--md-sys-color-on-primary)] border-transparent"
                        : "border-[var(--md-sys-color-outline-variant)] text-[var(--md-sys-color-on-surface-variant)]"
                    }`}
                  >
                    {b.label}
                  </button>
                ))}
              </div>
            </div>

            {category === "normal" && (
              <div className="md:col-span-2">
                <div className="text-[10px] font-bold uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)] mb-1">
                  Pergerakan Harga
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {(criteriaMeta?.price_moves || []).map((pm) => (
                    <label
                      key={pm.value}
                      className={`flex items-center gap-1 px-2 py-1 rounded-lg text-[10px] font-bold border cursor-pointer transition ${
                        priceMoves.includes(pm.value)
                          ? "bg-[var(--md-sys-color-primary)]/12 border-[var(--md-sys-color-primary)]/50 text-[var(--md-sys-color-primary)]"
                          : "border-[var(--md-sys-color-outline-variant)] text-[var(--md-sys-color-on-surface-variant)]"
                      }`}
                    >
                      <input
                        type="checkbox"
                        checked={priceMoves.includes(pm.value)}
                        onChange={() => togglePriceMove(pm.value)}
                        className="accent-[var(--md-sys-color-primary)]"
                      />
                      {pm.label}
                    </label>
                  ))}
                </div>
              </div>
            )}
          </div>
        )}

        {category === "bigPlayer" ? (
          <div className="text-[11px] text-[var(--md-sys-color-on-surface-variant)]">
            Kategori Big Player memakai transaksi T5 (KSEI major holder) — tidak bergantung rentang tanggal.
          </div>
        ) : null}
      </div>

      {error ? (
        <div className="rounded-xl border border-rose-500/40 bg-rose-500/10 px-3 py-2 text-[11px] text-rose-700 dark:text-rose-300">
          {error}
        </div>
      ) : null}

      {/* Hasil */}
      <div className="rounded-2xl bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] overflow-hidden">
        <div className="flex flex-wrap items-center justify-between gap-2 px-3 py-2 border-b border-[var(--md-sys-color-outline-variant)]/60">
          <span className="text-xs font-bold text-[var(--md-sys-color-on-surface)]">
            Hasil Scan {result ? `(${result.total} emiten)` : ""}
          </span>
          {result?.note ? (
            <span className="text-[10px] text-amber-700 dark:text-amber-400">{result.note}</span>
          ) : null}
        </div>

        <div className="overflow-x-auto max-h-[560px]">
          <table className="w-full text-left text-xs font-mono-nums">
            <thead className="sticky top-0 bg-[var(--md-sys-color-surface-container-high)] z-10">
              <tr className="text-[10px] uppercase tracking-wider text-[var(--md-sys-color-on-surface-variant)]">
                <th className="py-1.5 px-2">#</th>
                <th className="py-1.5 px-2">Kode</th>
                <th className="py-1.5 px-2">Emiten</th>
                <th className="py-1.5 px-2 text-right">Last</th>
                <th className="py-1.5 px-2 text-right">Change</th>
                <th className="py-1.5 px-2 text-right">Avg Trans (M)</th>
                <th className="py-1.5 px-2 text-center">Result</th>
                <th className="py-1.5 px-2">HASIL</th>
              </tr>
            </thead>
            <tbody className="divide-y divide-[var(--md-sys-color-outline-variant)]/30">
              {loading && !result ? (
                <tr>
                  <td colSpan={8} className="py-6 text-center text-[11px] text-[var(--md-sys-color-on-surface-variant)]">
                    Menghitung…
                  </td>
                </tr>
              ) : !result || result.rows.length === 0 ? (
                <tr>
                  <td colSpan={8} className="py-6 text-center text-[11px] text-[var(--md-sys-color-on-surface-variant)]">
                    {result?.note || "Tidak ada emiten yang lolos kriteria."}
                  </td>
                </tr>
              ) : (
                result.rows.map((r: IpoExplorerRow, i: number) => (
                  <tr
                    key={`${r.ticker}-${i}`}
                    onClick={() => onOpenTicker(r.ticker)}
                    className="hover:bg-[var(--md-sys-color-surface-container-high)]/70 cursor-pointer"
                  >
                    <td className="py-1.5 px-2 text-[var(--md-sys-color-outline)]">{i + 1}</td>
                    <td className="py-1.5 px-2 font-black text-[var(--md-sys-color-primary)]">{r.ticker}</td>
                    <td className="py-1.5 px-2 max-w-[180px] truncate" title={r.company_name}>
                      {r.company_name || "—"}
                    </td>
                    <td className="py-1.5 px-2 text-right">
                      {r.last_close ? r.last_close.toLocaleString("id-ID") : "—"}
                    </td>
                    <td
                      className={`py-1.5 px-2 text-right font-bold ${
                        r.price_change >= 0
                          ? "text-emerald-600 dark:text-emerald-400"
                          : "text-rose-600 dark:text-rose-400"
                      }`}
                    >
                      {r.price_change > 0 ? "+" : ""}
                      {r.price_change.toFixed(2)}%
                    </td>
                    <td className="py-1.5 px-2 text-right">{(r.avg_daily_value / 1e9).toFixed(1)}</td>
                    <td className="py-1.5 px-2 text-center">
                      <span className={`${bandarBadgeClass(r.result?.cls)} text-[10px] py-0.5 px-2 min-w-[74px]`}>
                        {r.result?.label || "—"}
                      </span>
                    </td>
                    <td className="py-1.5 px-2 text-[10px] text-[var(--md-sys-color-on-surface-variant)] max-w-[240px] truncate" title={r.hasil || r.detail}>
                      {r.hasil || r.detail}
                    </td>
                  </tr>
                ))
              )}
            </tbody>
          </table>
        </div>
      </div>
    </div>
  );
}