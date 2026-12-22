// Generate src/lib/phIcons.ts berisi hanya ikon ph: yang dipakai di src/.
// Jalankan ulang saat menambah nama ikon ph: baru: node scripts/gen-ph-icons.mjs
import { readdirSync, readFileSync, writeFileSync } from "node:fs";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";

const root = join(dirname(fileURLToPath(import.meta.url)), "..");
const src = join(root, "src");
const out = join(src, "lib", "phIcons.ts");
const full = JSON.parse(readFileSync(join(root, "node_modules/@iconify-json/ph/icons.json"), "utf8"));

function walk(dir) {
  return readdirSync(dir, { withFileTypes: true }).flatMap((e) =>
    e.isDirectory() ? walk(join(dir, e.name)) : /\.(ts|tsx)$/.test(e.name) ? [join(dir, e.name)] : []
  );
}

const used = new Set();
const other = new Set();
for (const file of walk(src)) {
  const text = readFileSync(file, "utf8");
  for (const m of text.matchAll(/["']([a-z0-9-]+):([a-z0-9-]+)["']/g)) {
    if (m[1] === "ph") used.add(m[2]);
    else if (["logos", "eos-icons"].includes(m[1])) other.add(`${m[1]}:${m[2]}`);
  }
}
if (other.size) {
  console.error("Ikon non-ph masih ada (ganti ke ph: dulu):", [...other].join(", "));
  process.exit(1);
}

const icons = {};
const missing = [];
for (const name of [...used].sort()) {
  if (full.icons[name]) icons[name] = full.icons[name];
  else missing.push(`ph:${name}`);
}
if (missing.length) {
  console.error("Ikon ph: tidak ditemukan di @iconify-json/ph:", missing.join(", "));
  process.exit(1);
}

const collection = { prefix: "ph", icons, width: full.width, height: full.height };
const body = `// AUTO-GENERATED oleh scripts/gen-ph-icons.mjs — jangan edit manual.\nexport default ${JSON.stringify(collection)};\n`;
writeFileSync(out, body);
console.log(`phIcons.ts: ${Object.keys(icons).length} ikon, ${body.length} bytes`);
