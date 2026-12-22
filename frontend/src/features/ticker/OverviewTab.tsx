import { Icon } from "@iconify/react";
import ReactECharts from "echarts-for-react";
import { fmtRp, signedColor, getProfileTextColor } from "@/lib/format";
import { useChartTheme } from "@/lib/chartTheme";
import {
  TopBrokerSummaryCard,
  PricePerformanceCard,
  ProfileBrokerDetailCard,
} from "./OverviewTables";
import type { TickerDetailData } from "./types";

export default function OverviewTab({ data, isLoading }: { data?: TickerDetailData; isLoading: boolean }) {
  const t = useChartTheme();
  if (isLoading) {
    return (
      <div className="text-[var(--md-sys-color-on-surface-variant)] text-xs font-mono font-bold animate-pulse">
        Memuat ringkasan overview...
      </div>
    );
  }
  if (!data || data.error) {
    return <div className="text-rose-500 text-xs font-mono font-bold">{data?.error || "Tidak ada data"}</div>;
  }

  const chartData = (data.price_chart || []).map((p) => {
    const sig = (data.signal_overlay || []).find((s) => s.date === p.date);
    return {
      ...p,
      signal: sig?.signal || null,
      signalScore: sig?.score ?? null,
      bandar_vwap: p.bandar_vwap ?? null,
    };
  });

  const retail = data.retail_summary || null;
  const profileFlow = data.profile_flow || [];
  const maxProfileAbs = Math.max(...profileFlow.map((r) => Math.abs(r.net)), 1);

  const axisLabel = { color: t.onSurfaceVariant, fontSize: 10, fontWeight: 600 };
  const tooltipBase = {
    trigger: "axis" as const,
    backgroundColor: t.surfaceHigh,
    borderColor: t.outlineVariant,
    textStyle: { color: t.onSurface, fontSize: 11, fontWeight: 700, fontFamily: "Inter, sans-serif" },
  };

  const priceOption = {
    animation: false,
    grid: { left: 8, right: 8, top: 8, bottom: 8, containLabel: true },
    xAxis: {
      type: "category",
      data: chartData.map((p) => p.date),
      axisLabel,
      axisLine: { lineStyle: { color: t.outlineVariant } },
      axisTick: { show: false },
    },
    yAxis: [
      {
        type: "value",
        scale: true,
        axisLabel,
        splitLine: { lineStyle: { color: t.splitLine, type: "dashed" } },
      },
      { type: "value", position: "right", axisLabel, splitLine: { show: false } },
    ],
    tooltip: {
      ...tooltipBase,
      formatter: (params: Array<{ seriesName: string; value: number; marker: string; axisValue: string }>) => {
        if (!params?.length) return "";
        const rows = params.map((p) => {
          const value =
            p.seriesName === "Bandar VWAP"
              ? `Rp ${Number(p.value ?? 0).toLocaleString("id-ID")}`
              : fmtRp(Number(p.value ?? 0));
          return `${p.marker} ${p.seriesName}: <b>${value}</b>`;
        });
        return `<div style="font-weight:800;margin-bottom:4px;color:${t.onSurfaceVariant}">${params[0].axisValue}</div>${rows.join("<br/>")}`;
      },
    },
    series: [
      {
        name: "Volume",
        type: "bar",
        yAxisIndex: 1,
        data: chartData.map((p) => Number(p.volume ?? 0)),
        itemStyle: { color: t.isDark ? "rgba(202,196,208,0.3)" : "rgba(121,116,126,0.3)" },
        barMaxWidth: 16,
      },
      {
        name: "Close",
        type: "line",
        yAxisIndex: 0,
        data: chartData.map((p) => p.close),
        smooth: true,
        symbol: "none",
        lineStyle: { width: 2.5, color: "#f59e0b" },
        itemStyle: { color: "#f59e0b" },
      },
      {
        name: "Bandar VWAP",
        type: "line",
        yAxisIndex: 0,
        data: chartData.map((p) => p.bandar_vwap ?? null),
        smooth: true,
        symbol: "none",
        connectNulls: true,
        lineStyle: { width: 2, color: "#ec4899", type: "dashed" },
        itemStyle: { color: "#ec4899" },
      },
    ],
  };

  const smartOption = {
    animation: false,
    grid: { left: 8, right: 8, top: 8, bottom: 8, containLabel: true },
    xAxis: {
      type: "category",
      data: (data.smart_daily || []).map((r) => r.date),
      axisLabel,
      axisLine: { lineStyle: { color: t.outlineVariant } },
      axisTick: { show: false },
    },
    yAxis: [
      {
        type: "value",
        scale: true,
        axisLabel,
        splitLine: { lineStyle: { color: t.splitLine, type: "dashed" } },
      },
      { type: "value", position: "right", axisLabel, splitLine: { show: false } },
    ],
    tooltip: {
      ...tooltipBase,
      formatter: (params: Array<{ seriesName: string; value: number; marker: string; axisValue: string }>) => {
        if (!params?.length) return "";
        const rows = params.map((p) => `${p.marker} ${p.seriesName}: <b>${fmtRp(Number(p.value ?? 0))}</b>`);
        return `<div style="font-weight:800;margin-bottom:4px;color:${t.onSurfaceVariant}">${params[0].axisValue}</div>${rows.join("<br/>")}`;
      },
    },
    series: [
      {
        name: "Smart Net",
        type: "bar",
        yAxisIndex: 0,
        barMaxWidth: 16,
        data: (data.smart_daily || []).map((r) => ({
          value: r.smart_net,
          itemStyle: {
            color: (r.smart_net ?? 0) >= 0 ? t.positive : t.negative,
            opacity: 0.9,
            borderRadius: [3, 3, 0, 0],
          },
        })),
        markLine: {
          silent: true,
          symbol: "none",
          label: { show: false },
          lineStyle: { color: t.outline, width: 1 },
          data: [{ yAxis: 0 }],
        },
      },
      {
        name: "Cumulative Net",
        type: "line",
        yAxisIndex: 1,
        data: (data.smart_daily || []).map((r) => r.cumulative_net),
        smooth: true,
        symbol: "none",
        lineStyle: { width: 2.5, color: "#38bdf8" },
        itemStyle: { color: "#38bdf8" },
      },
    ],
  };

  return (
    <div className="space-y-5">
      <div className="grid grid-cols-1 lg:grid-cols-[1.6fr_1fr] gap-5">
        <div className="bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] rounded-2xl p-5 shadow-xs">
          <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2 mb-4">
            <div>
              <div className="flex items-center gap-2">
                <h3 className="text-sm sm:text-base font-bold text-[var(--md-sys-color-on-surface)] tracking-tight">
                  Price, Volume &amp; Bandar VWAP
                </h3>
                {data.bandar_pnl_pct !== null && data.bandar_pnl_pct !== undefined && (
                  <span
                    className={`text-[10px] font-mono font-bold px-2 py-0.5 rounded-full border ${
                      data.bandar_pnl_pct >= 0
                        ? "bg-emerald-500/10 text-emerald-500 border-emerald-500/30"
                        : "bg-rose-500/10 text-rose-500 border-rose-500/30"
                    }`}
                  >
                    Bandar {data.bandar_pnl_pct >= 0 ? `+${data.bandar_pnl_pct}% Floating Profit` : `${data.bandar_pnl_pct}% Underwater`}
                  </span>
                )}
              </div>
              <p className="text-[11px] text-[var(--md-sys-color-on-surface-variant)]">
                Korelasi pergerakan harga close terhadap volume &amp; harga modal akumulasi bandar
              </p>
            </div>
            <div className="flex items-center gap-3 text-[10px] font-mono font-bold flex-wrap">
              <span className="flex items-center gap-1.5 text-amber-500">
                <span className="w-2.5 h-0.5 bg-amber-500"></span> Close
              </span>
              {data.bandar_vwap && (
                <span
                  className="flex items-center gap-1.5 text-pink-500"
                  title="Volume-Weighted Average Price dari Top 5 Broker Akumulasi"
                >
                  <span className="w-2.5 h-0.5 bg-pink-500 border-b border-dashed"></span> Bandar VWAP (Rp{" "}
                  {data.bandar_vwap.toLocaleString("id-ID")})
                </span>
              )}
              <span className="flex items-center gap-1.5 text-[var(--md-sys-color-on-surface-variant)]">
                <span className="w-2 h-2 bg-[var(--md-sys-color-outline)] rounded-xs"></span> Volume
              </span>
            </div>
          </div>

          <div className="h-72">
            <ReactECharts option={priceOption} notMerge style={{ height: "100%", width: "100%", zIndex: 0 }} />
          </div>
        </div>

        <div className="space-y-5">
          <TopBrokerSummaryCard rows={data.broker_summary || []} />
          <PricePerformanceCard rows={data.price_performance || []} />
        </div>
      </div>

      {retail && (
        <div className="bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] rounded-2xl p-5 shadow-xs">
          <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3 mb-4 pb-3 border-b border-[var(--md-sys-color-outline-variant)]/60">
            <div className="flex items-center gap-2.5">
              <div className="w-8 h-8 rounded-xl bg-indigo-500/10 text-indigo-500 flex items-center justify-center shrink-0">
                <Icon icon="ph:users-three-bold" width="18" />
              </div>
              <div>
                <h3 className="text-sm sm:text-base font-bold text-[var(--md-sys-color-on-surface)] tracking-tight">
                  Retail vs. Smart Money Divergence Radar
                </h3>
                <p className="text-[11px] text-[var(--md-sys-color-on-surface-variant)]">
                  Monitoring aksi broker ritel (YP, PD, XC, KK, NI, XL, SQ) vs institusi smart money
                </p>
              </div>
            </div>
            <div className="flex items-center gap-2">
              <span
                className={`text-xs font-bold px-3 py-1 rounded-full border shadow-2xs ${
                  retail.sentiment_tone === "positive"
                    ? "bg-emerald-500/10 text-emerald-500 border-emerald-500/30"
                    : retail.sentiment_tone === "negative"
                    ? "bg-rose-500/10 text-rose-500 border-rose-500/30"
                    : retail.sentiment_tone === "primary"
                    ? "bg-blue-500/10 text-blue-500 border-blue-500/30"
                    : "bg-amber-500/10 text-amber-500 border-amber-500/30"
                }`}
              >
                {retail.sentiment}
              </span>
            </div>
          </div>

          <p className="text-xs font-medium text-[var(--md-sys-color-on-surface-variant)] leading-relaxed mb-4">
            💡 {retail.sentiment_desc}
          </p>

          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3 mb-4">
            <div className="bg-[var(--md-sys-color-surface-container-high)] rounded-xl p-3 border border-[var(--md-sys-color-outline-variant)]/40">
              <div className="text-[10px] font-mono font-bold text-[var(--md-sys-color-on-surface-variant)] uppercase tracking-wider mb-1">
                Net Smart Money (Akumulasi)
              </div>
              <div className="text-sm sm:text-base font-mono font-extrabold" style={{ color: signedColor(retail.smart_cum_net) }}>
                {fmtRp(retail.smart_cum_net)}
              </div>
            </div>

            <div className="bg-[var(--md-sys-color-surface-container-high)] rounded-xl p-3 border border-[var(--md-sys-color-outline-variant)]/40">
              <div className="text-[10px] font-mono font-bold text-[var(--md-sys-color-on-surface-variant)] uppercase tracking-wider mb-1">
                Net Retail Flow (Partisipasi)
              </div>
              <div className="text-sm sm:text-base font-mono font-extrabold" style={{ color: signedColor(retail.retail_cum_net) }}>
                {fmtRp(retail.retail_cum_net)}
              </div>
            </div>

            <div className="bg-[var(--md-sys-color-surface-container-high)] rounded-xl p-3 border border-[var(--md-sys-color-outline-variant)]/40">
              <div className="text-[10px] font-mono font-bold text-[var(--md-sys-color-on-surface-variant)] uppercase tracking-wider mb-1">
                Top Broker Ritel Teraktif
              </div>
              <div className="flex flex-wrap gap-1.5 mt-1">
                {(retail.top_retail_brokers || []).map((b, idx) => (
                  <span
                    key={idx}
                    className="text-[10px] font-mono font-bold px-2 py-0.5 rounded-md bg-[var(--md-sys-color-surface)] border border-[var(--md-sys-color-outline-variant)]"
                    style={{ color: signedColor(b.net) }}
                    title={`Buy: ${fmtRp(b.buy)} | Sell: ${fmtRp(b.sell)}`}
                  >
                    {b.broker}: {fmtRp(b.net)}
                  </span>
                ))}
              </div>
            </div>
          </div>
        </div>
      )}

      <div className="grid grid-cols-1 lg:grid-cols-[1.1fr_0.9fr] gap-5">
        <div className="bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] rounded-2xl p-5 shadow-xs">
          <h3 className="text-sm sm:text-base font-bold text-[var(--md-sys-color-on-surface)] mb-4 tracking-tight">
            Smart-Money Daily Flow
          </h3>
          <div className="h-64">
            <ReactECharts option={smartOption} notMerge style={{ height: "100%", width: "100%", zIndex: 0 }} />
          </div>
        </div>

        <div className="bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] rounded-2xl p-5 shadow-xs">
          <h3 className="text-sm sm:text-base font-bold text-[var(--md-sys-color-on-surface)] mb-4 tracking-tight">
            Participant Profile Net Flow
          </h3>
          {profileFlow.length === 0 ? (
            <p className="text-xs font-mono font-medium text-[var(--md-sys-color-on-surface-variant)]">
              Tidak ada arus profil transaksi untuk periode ini.
            </p>
          ) : (
            <div className="space-y-4">
              {profileFlow.map((row, i) => {
                const width = Math.max(3, (Math.abs(row.net) / maxProfileAbs) * 100);
                return (
                  <div key={i}>
                    <div className="flex justify-between items-center text-xs mb-1.5">
                      <span className="font-bold uppercase tracking-wider" style={{ color: getProfileTextColor(row.label) }}>
                        {row.label}
                      </span>
                      <span className="font-mono font-bold" style={{ color: signedColor(row.net) }}>
                        {fmtRp(row.net)}
                      </span>
                    </div>
                    <div className="h-2 bg-[var(--md-sys-color-surface-container-high)] rounded-full overflow-hidden border border-[var(--md-sys-color-outline-variant)]">
                      <div
                        className="h-full rounded-full transition-all duration-700"
                        style={{ width: `${width}%`, backgroundColor: signedColor(row.net) }}
                      />
                    </div>
                  </div>
                );
              })}
            </div>
          )}
        </div>
      </div>

      <ProfileBrokerDetailCard rows={data.profile_broker_detail || []} />
    </div>
  );
}
