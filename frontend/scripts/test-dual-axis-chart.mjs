// Jaring pengaman chart ECharts: render DualAxisFlowChart + cek series terbentuk.
// Jalankan: npm run test:chart  (atau node --test scripts/test-dual-axis-chart.mjs)
import test from "node:test";
import assert from "node:assert/strict";
import { mkdtemp, writeFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { createRequire } from "node:module";
import esbuild from "esbuild";

const require = createRequire(import.meta.url);

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), "..");

test("DualAxisFlowChart render data contoh tanpa error dan series terbentuk", async () => {
  const dir = await mkdtemp(path.join(tmpdir(), "lt-chart-test-"));
  try {
    const mock = path.join(dir, "echarts-mock.tsx");
    await writeFile(
      mock,
      `export default function Mock(props: any) { (globalThis as any).__chartOption = props.option; return null; }\n`
    );
    const entry = path.join(dir, "entry.tsx");
    await writeFile(
      entry,
      `
import { renderToString } from "react-dom/server";
import DualAxisFlowChart from "@/components/ui/DualAxisFlowChart";

const data = [
  { date: "2026-12-18", close: 7200, net: 1200000000, daily: 100000000 },
  { date: "2026-12-19", close: 7250, net: 1500000000, daily: 300000000 },
  { date: "2026-12-22", close: 7180, net: 1100000000, daily: -400000000 },
];
const html = renderToString(
  <DualAxisFlowChart
    data={data}
    priceKey="close"
    priceLabel="IHSG"
    flowKey="net"
    dailyFlowKey="daily"
    isNetOutflow={false}
    gradientOffset={0.5}
  />
);
export default html;
`
    );
    const out = path.join(dir, "bundle.cjs");
    await esbuild.build({
      entryPoints: [entry],
      outfile: out,
      bundle: true,
      platform: "node",
      format: "cjs",
      jsx: "automatic",
      logLevel: "silent",
      alias: { "@": path.join(root, "src"), "echarts-for-react": mock },
      nodePaths: [path.join(root, "node_modules")],
    });
    require(out);
    const option = globalThis.__chartOption;
    assert.ok(option, "option ECharts harus terkirim ke ReactECharts");
    assert.equal(option.xAxis.data.length, 3);
    assert.equal(option.series.length, 2);
    assert.deepEqual(
      option.series.map((s) => [s.name, s.type, s.yAxisIndex, s.data.length]),
      [
        ["Kumulatif Flow", "line", 1, 3],
        ["IHSG", "line", 0, 3],
      ]
    );
    assert.deepEqual(option.series[1].data, [7200, 7250, 7180]);
    assert.ok(String(option.tooltip.formatter([{ dataIndex: 1 }])).includes("IHSG"));
  } finally {
    await rm(dir, { recursive: true, force: true });
  }
});
