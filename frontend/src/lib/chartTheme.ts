import { useAppStore } from "@/store/useAppStore";

// Warna canvas ECharts tidak bisa memakai var(--...), jadi dipetakan dari tema aktif.
export function useChartTheme() {
  const isDark = useAppStore((s) => s.theme) === "dark";
  return {
    isDark,
    surfaceHigh: isDark ? "#2B2930" : "#ECE6F0",
    onSurface: isDark ? "#E6E0E9" : "#1D1B20",
    onSurfaceVariant: isDark ? "#CAC4D0" : "#49454F",
    outline: isDark ? "#938F99" : "#79747E",
    outlineVariant: isDark ? "#49454F" : "#CAC4D0",
    positive: isDark ? "#10B981" : "#166534",
    negative: isDark ? "#F43F5E" : "#991B1B",
    splitLine: isDark ? "rgba(255,255,255,0.08)" : "rgba(0,0,0,0.06)",
  };
}

export type ChartTheme = ReturnType<typeof useChartTheme>;
