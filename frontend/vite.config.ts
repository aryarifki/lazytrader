import { defineConfig } from "vite";
import react from "@vitejs/plugin-react";
import tailwindcss from "@tailwindcss/vite";
import path from "node:path";
import { readdir, readFile, writeFile, stat } from "node:fs/promises";
import { promisify } from "node:util";
import { gzip } from "node:zlib";

const gzipAsync = promisify(gzip);

// Precompress aset teks hasil build ke .gz agar server bisa menyajikannya langsung.
function precompressGzip() {
  return {
    name: "precompress-gzip",
    apply: "build" as const,
    async closeBundle() {
      const dist = path.resolve(__dirname, "dist");
      for (const rel of await readdir(dist, { recursive: true })) {
        if (!/\.(js|css|html|svg|json)$/i.test(rel)) continue;
        const file = path.join(dist, rel);
        if ((await stat(file)).size < 1024) continue;
        await writeFile(`${file}.gz`, await gzipAsync(await readFile(file), { level: 9 }));
      }
    },
  };
}

export default defineConfig({
  plugins: [react(), tailwindcss(), precompressGzip()],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "./src"),
    },
  },
  server: {
    port: 5173,
    proxy: {
      "/api": {
        target: "http://127.0.0.1:8099",
        changeOrigin: true,
      },
    },
  },
  build: {
    outDir: "dist",
    sourcemap: false,
    rollupOptions: {
      output: {
        manualChunks: {
          "react-vendor": ["react", "react-dom", "react-router-dom"],
          "charts-echarts": ["echarts", "echarts-for-react"],
        },
      },
    },
  },
});
