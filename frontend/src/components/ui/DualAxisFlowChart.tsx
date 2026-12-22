import ReactECharts from "echarts-for-react";
import { fmtRadarFlow, signedColor } from "@/lib/format";
import { useChartTheme } from "@/lib/chartTheme";

interface Props<T extends { date: string }> {
  data: T[];
  priceKey: string;
  priceLabel: string;
  flowKey: string;
  dailyFlowKey: string;
  isNetOutflow: boolean;
  gradientOffset: number;
}

function formatShortDate(dateStr: string): string {
  if (!dateStr) return "";
  const parts = dateStr.split("-");
  if (parts.length !== 3) return dateStr;
  const months = ["Jan", "Feb", "Mar", "Apr", "Mei", "Jun", "Jul", "Agu", "Sep", "Okt", "Nov", "Des"];
  return `${parseInt(parts[2], 10)} ${months[parseInt(parts[1], 10) - 1]}`;
}

// Grafik 2 sumbu: close indeks/IHSG (kiri) vs kumulatif net foreign (kanan).
export default function DualAxisFlowChart<T extends { date: string }>({
  data,
  priceKey,
  priceLabel,
  flowKey,
  dailyFlowKey,
  isNetOutflow,
  gradientOffset,
}: Props<T>) {
  const t = useChartTheme();
  const flowColor = isNetOutflow ? "#f43f5e" : "#10b981";
  const num = (p: T, key: string) => Number((p as unknown as Record<string, unknown>)[key] ?? 0);
  const dates = data.map((p) => p.date);
  const prices = data.map((p) => num(p, priceKey));
  const flows = data.map((p) => num(p, flowKey));

  const option = {
    animation: false,
    grid: { left: 8, right: 8, top: 8, bottom: 8, containLabel: true },
    xAxis: {
      type: "category",
      data: dates,
      boundaryGap: false,
      axisTick: { show: false },
      axisLine: { lineStyle: { color: t.outlineVariant } },
      axisLabel: { formatter: formatShortDate, color: t.onSurfaceVariant, fontSize: 10 },
    },
    yAxis: [
      {
        type: "value",
        scale: true,
        axisLabel: {
          formatter: (v: number) => Math.round(v).toLocaleString("id-ID"),
          color: t.onSurfaceVariant,
          fontSize: 10,
        },
        splitLine: { lineStyle: { color: t.splitLine, type: "dashed" } },
      },
      {
        type: "value",
        scale: true,
        position: "right",
        axisLabel: { formatter: (v: number) => fmtRadarFlow(Number(v)), color: t.onSurfaceVariant, fontSize: 10 },
        splitLine: { show: false },
      },
    ],
    tooltip: {
      trigger: "axis",
      backgroundColor: t.surfaceHigh,
      borderColor: t.outlineVariant,
      textStyle: { color: t.onSurface, fontSize: 11, fontFamily: "Inter, sans-serif" },
      formatter: (params: Array<{ dataIndex: number }>) => {
        const p = data[params?.[0]?.dataIndex];
        if (!p) return "";
        const daily = num(p, dailyFlowKey);
        const cum = num(p, flowKey);
        return `<div style="font-weight:700;border-bottom:1px solid ${t.outlineVariant};margin-bottom:4px;padding-bottom:3px;color:${t.onSurfaceVariant}">Tanggal: <span style="color:${t.onSurface}">${p.date}</span></div>`
          + `<div>${priceLabel}: <b>${num(p, priceKey).toLocaleString("id-ID")}</b></div>`
          + `<div>Foreign Net (Hari Ini): <b style="color:${signedColor(daily)}">${daily > 0 ? "+" : ""}${fmtRadarFlow(daily)}</b></div>`
          + `<div>Kumulatif Flow: <b style="color:${signedColor(cum)}">${cum > 0 ? "+" : ""}${fmtRadarFlow(cum)}</b></div>`;
      },
    },
    series: [
      {
        name: "Kumulatif Flow",
        type: "line",
        yAxisIndex: 1,
        data: flows,
        smooth: true,
        symbol: "none",
        lineStyle: { width: 2, color: flowColor },
        itemStyle: { color: flowColor },
        areaStyle: {
          color: {
            type: "linear",
            x: 0,
            y: 0,
            x2: 0,
            y2: 1,
            colorStops: [
              { offset: gradientOffset, color: "rgba(16,185,129,0.35)" },
              { offset: gradientOffset, color: "rgba(244,63,94,0.35)" },
              { offset: 1, color: isNetOutflow ? "rgba(244,63,94,0.05)" : "rgba(16,185,129,0.05)" },
            ],
          },
        },
        markLine: {
          silent: true,
          symbol: "none",
          label: { show: false },
          lineStyle: { color: t.outline, type: "dashed", opacity: 0.6 },
          data: [{ yAxis: 0 }],
        },
      },
      {
        name: priceLabel,
        type: "line",
        yAxisIndex: 0,
        data: prices,
        smooth: true,
        symbol: "none",
        lineStyle: { width: 2.5, color: "#38bdf8" },
        itemStyle: { color: "#38bdf8" },
      },
    ],
  };

  return <ReactECharts option={option} notMerge style={{ height: "100%", width: "100%", zIndex: 0 }} />;
}
