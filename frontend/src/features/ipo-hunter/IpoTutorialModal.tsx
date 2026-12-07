import { useEffect, useState } from "react";
import { Icon } from "@iconify/react";
import type { IpoMainView } from "./ipoTypes";

interface TutorialStep {
  title: string;
  desc: string;
  actionLabel?: string;
  onAction?: () => void;
}

interface TutorialTab {
  id: "start" | "card" | "list" | "scr";
  label: string;
  icon: string;
  steps: TutorialStep[];
}

interface IpoTutorialModalProps {
  open: boolean;
  onClose: () => void;
  onNavigateView: (view: IpoMainView) => void;
  onTryLatestTicker?: () => void;
  onTryAfterMode?: () => void;
}

const SEEN_KEY = "ipoTutSeen";

export default function IpoTutorialModal({
  open,
  onClose,
  onNavigateView,
  onTryLatestTicker,
  onTryAfterMode,
}: IpoTutorialModalProps) {
  const [activeTab, setActiveTab] = useState<TutorialTab["id"]>("start");

  const handleClose = () => {
    try {
      localStorage.setItem(SEEN_KEY, "1");
    } catch {
      // ignore storage errors
    }
    onClose();
  };

  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") handleClose();
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open]);

  if (!open) return null;

  const tabs: TutorialTab[] = [
    {
      id: "start",
      label: "Mulai & Baca Chart",
      icon: "ph:chart-line-up-duotone",
      steps: [
        {
          title: "1. Pilih Saham IPO",
          desc: "Ketik kode saham di kolom Input Kode IPO, atau klik salah satu chip pada baris IPO Terbaru di bagian atas.",
          actionLabel: onTryLatestTicker ? "Coba Saham Terbaru" : undefined,
          onAction: onTryLatestTicker
            ? () => {
                onNavigateView("analisis");
                onTryLatestTicker();
                handleClose();
              }
            : undefined,
        },
        {
          title: "2. Mode After IPO vs Periodic",
          desc: "Klik tombol IPO Date untuk Mode After IPO (analisis dihitung sejak hari pertama listing / D0). Untuk rentang tertentu, pilih Manual Start & End.",
          actionLabel: onTryAfterMode ? "Coba Mode After IPO" : undefined,
          onAction: onTryAfterMode
            ? () => {
                onNavigateView("analisis");
                onTryAfterMode();
                handleClose();
              }
            : undefined,
        },
        {
          title: "3. Pilih Periode Langsung di Chart",
          desc: "Klik 1x pada candle awal (Start), geser kursor untuk melihat area highlight, lalu klik candle akhir (End) untuk langsung memicu analisis Periodic. Gunakan tombol Hapus Tanggal untuk reset ke hari terakhir, atau tombol − / + untuk zoom.",
        },
      ],
    },
    {
      id: "card",
      label: "Membaca Card Analisis",
      icon: "ph:cards-duotone",
      steps: [
        {
          title: "1. Top Buyer & Top Seller",
          desc: "Menampilkan broker pembeli dan penjual terbesar pada rentang tanggal terpilih beserta rata-rata harga (Avg) dan persentase volume.",
        },
        {
          title: "2. Underwriter",
          desc: "Menampilkan daftar broker penjamin emisi IPO saham terkait. Badge LEAD menandai Lead Underwriter untuk memantau aksi buyback/support.",
        },
        {
          title: "3. Retail Action & Badge Bandar Inline",
          desc: "Menampilkan net dan transaksi broker ritel. Broker ritel yang terindikasi dipakai bandar ditandai badge Bandar · Auto (klik untuk toggle ON/OFF), atau klik + Bandar pada baris broker lain untuk menandai manual.",
        },
        {
          title: "4. Donut & Tab Info (BEI 1%)",
          desc: "Card Donut merangkum porsi Net Buyer vs Net Seller tiap kategori broker. Buka tab Info di kolom kanan untuk melihat detail harga IPO, penjatahan, valuasi, serta kepemilikan pemegang saham >= 1% (BEI) & Free Float.",
        },
      ],
    },
    {
      id: "list",
      label: "IPO List",
      icon: "ph:table-duotone",
      steps: [
        {
          title: "1. Filter Daftar IPO",
          desc: "Telusuri seluruh emiten IPO beserta filter Underwriter, Lead saja, Nilai IPO, Tahun IPO, dan pencarian kode/nama perusahaan.",
          actionLabel: "Buka IPO List",
          onAction: () => {
            onNavigateView("list");
            handleClose();
          },
        },
        {
          title: "2. Tampilan Info & Kinerja",
          desc: "Ganti tampilan Info (harga IPO, lembar ditawarkan, penjatahan) ke Kinerja untuk membandingkan performa historis Day 1 hingga Day 10, 2W, 1M, dan 3M. Klik kode saham untuk langsung membuka analisisnya.",
        },
      ],
    },
    {
      id: "scr",
      label: "Screener",
      icon: "ph:funnel-duotone",
      steps: [
        {
          title: "1. Periode & Filter Dasar",
          desc: "Pilih periode evaluasi (1, 5, 10, 20 hari, rentang tanggal manual, atau After IPO), lalu saring berdasarkan Tahun IPO dan Nilai IPO.",
          actionLabel: "Buka Screener",
          onAction: () => {
            onNavigateView("screener");
            handleClose();
          },
        },
        {
          title: "2. Preset & Multi-Kondisi",
          desc: "Gunakan preset cepat Top Performer, Top Loser, atau Volume Melonjak, atau tambahkan kombinasi kondisi metrik (Underwriter Buyback, Retail Sell, Net Institusi, dll.) untuk menyaring kandidat terbaik.",
        },
      ],
    },
  ];

  const currentTab = tabs.find((t) => t.id === activeTab) || tabs[0];

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/55 backdrop-blur-xs p-4"
      onClick={handleClose}
      role="dialog"
      aria-modal="true"
      aria-label="Panduan IPO Hunter Pro"
    >
      <div
        className="w-full max-w-2xl rounded-2xl bg-[var(--md-sys-color-surface-container)] border border-[var(--md-sys-color-outline-variant)] shadow-2xl overflow-hidden"
        onClick={(e) => e.stopPropagation()}
      >
        {/* Header */}
        <div className="flex items-center justify-between px-5 py-3.5 border-b border-[var(--md-sys-color-outline-variant)]">
          <div className="flex items-center gap-2.5">
            <div className="w-8 h-8 rounded-lg bg-[var(--md-sys-color-primary-container)] text-[var(--md-sys-color-on-primary-container)] flex items-center justify-center">
              <Icon icon="ph:book-open-text-duotone" width="18" />
            </div>
            <div>
              <h2 className="text-sm font-black tracking-tight">Panduan IPO Hunter Pro</h2>
              <p className="text-[11px] text-[var(--md-sys-color-on-surface-variant)]">
                Ringkasan fitur &amp; cara baca analisis
              </p>
            </div>
          </div>
          <button
            type="button"
            onClick={handleClose}
            className="w-8 h-8 rounded-lg flex items-center justify-center text-sm font-bold text-[var(--md-sys-color-on-surface-variant)] hover:bg-[var(--md-sys-color-surface-container-high)] hover:text-[var(--md-sys-color-on-surface)] transition cursor-pointer"
            aria-label="Tutup panduan"
          >
            ✕
          </button>
        </div>

        {/* Tabs */}
        <div className="flex flex-wrap gap-1.5 px-5 py-2.5 bg-[var(--md-sys-color-surface-container-high)]/60 border-b border-[var(--md-sys-color-outline-variant)]">
          {tabs.map((t) => (
            <button
              key={t.id}
              type="button"
              onClick={() => setActiveTab(t.id)}
              className={`flex items-center gap-1.5 px-3 py-1.5 rounded-lg text-xs font-bold transition cursor-pointer ${
                activeTab === t.id
                  ? "bg-[var(--md-sys-color-primary)] text-[var(--md-sys-color-on-primary)]"
                  : "text-[var(--md-sys-color-on-surface-variant)] hover:text-[var(--md-sys-color-on-surface)] hover:bg-[var(--md-sys-color-surface-container)]"
              }`}
            >
              <Icon icon={t.icon} width="14" />
              <span>{t.label}</span>
            </button>
          ))}
        </div>

        {/* Body */}
        <div className="p-5 space-y-3 max-h-[60vh] overflow-y-auto">
          {currentTab.steps.map((step) => (
            <div
              key={step.title}
              className="p-3.5 rounded-xl bg-[var(--md-sys-color-surface-container-high)]/45 border border-[var(--md-sys-color-outline-variant)]/70 space-y-2"
            >
              <div className="flex flex-wrap items-center justify-between gap-2">
                <h3 className="text-xs font-extrabold text-[var(--md-sys-color-on-surface)]">{step.title}</h3>
                {step.actionLabel && step.onAction && (
                  <button
                    type="button"
                    onClick={step.onAction}
                    className="px-2.5 py-1 rounded-md text-[10.5px] font-bold bg-[var(--md-sys-color-primary-container)] text-[var(--md-sys-color-on-primary-container)] border border-[var(--md-sys-color-primary)]/30 hover:opacity-90 transition cursor-pointer"
                  >
                    {step.actionLabel} →
                  </button>
                )}
              </div>
              <p className="text-xs leading-relaxed text-[var(--md-sys-color-on-surface-variant)]">{step.desc}</p>
            </div>
          ))}
        </div>

        {/* Footer */}
        <div className="flex items-center justify-end px-5 py-3 border-t border-[var(--md-sys-color-outline-variant)] bg-[var(--md-sys-color-surface-container-high)]/30">
          <button
            type="button"
            onClick={handleClose}
            className="px-4 py-1.5 rounded-lg text-xs font-bold bg-[var(--md-sys-color-primary)] text-[var(--md-sys-color-on-primary)] hover:opacity-90 transition cursor-pointer"
          >
            Selesai
          </button>
        </div>
      </div>
    </div>
  );
}
