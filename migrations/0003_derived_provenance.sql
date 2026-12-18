-- 0003_derived_provenance.sql
-- Aditif & backward-compatible (Tahap 4): provenance per baris untuk tabel turunan.
-- Tidak mengubah kolom/PK inti, tidak menghapus data, tidak mengubah tipe.
-- Semua kolom nullable: baris lama tetap NULL = legacy (tidak diketahui sumbernya).
BEGIN;

-- 1. broker_flow: pembeda jalur Stockbit (nilai rupiah asli) vs cts_derived (taksiran).
ALTER TABLE public.broker_flow ADD COLUMN IF NOT EXISTS source VARCHAR(16);
ALTER TABLE public.broker_flow ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS broker_flow_source_date_idx ON public.broker_flow (source, date);

-- 2. MMD: candle sudah punya file_name; tambah source eksplisit.
ALTER TABLE terminal_engine.mmd_daily_candles ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE terminal_engine.mmd_daily_candles ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS mmd_daily_candles_source_date_idx
    ON terminal_engine.mmd_daily_candles (source, date_iso);

-- 3. MMD features (materialized) — provenance ikut baris turunan.
ALTER TABLE terminal_engine.mmd_daily_features ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE terminal_engine.mmd_daily_features ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;

-- 4. Foreign flow: daily + screener + ihsg summary.
ALTER TABLE terminal_engine.foreign_flow_daily ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE terminal_engine.foreign_flow_daily ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;
ALTER TABLE terminal_engine.foreign_flow_screener ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE terminal_engine.foreign_flow_screener ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;
ALTER TABLE terminal_engine.foreign_flow_ihsg_summary ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE terminal_engine.foreign_flow_ihsg_summary ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;

-- 5. Konglo screener.
ALTER TABLE terminal_engine.konglo_groups ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE terminal_engine.konglo_groups ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;
ALTER TABLE terminal_engine.konglo_stock_summary ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE terminal_engine.konglo_stock_summary ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;

-- 6. IPO Hunter: ipo_hunter_daily sudah punya source (ct_csv|mmd_tail). Master/D0 ditambah.
ALTER TABLE terminal_engine.ipo_hunter_master ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE terminal_engine.ipo_hunter_master ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;
ALTER TABLE terminal_engine.ipo_hunter_d0 ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE terminal_engine.ipo_hunter_d0 ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;

-- 7. Scanner: analytics_daily_signals & signals diberi provenance jalur turunan.
ALTER TABLE public.analytics_daily_signals ADD COLUMN IF NOT EXISTS source VARCHAR(24);
ALTER TABLE public.analytics_daily_signals ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;
ALTER TABLE public.signals ADD COLUMN IF NOT EXISTS source VARCHAR(24);

COMMIT;
