-- 0001_ingestion_provenance.sql
-- Aditif & backward-compatible: provenance per baris tanpa mengubah kolom/PK inti.
-- Disetujui Adryan 2026-12-18 (Tahap 1).

BEGIN;

-- 1. Ledger setiap run ingestion (satu baris per tabel target per run).
CREATE TABLE IF NOT EXISTS public.ingestion_runs (
    id            BIGSERIAL PRIMARY KEY,
    source        TEXT        NOT NULL,
    target_table  TEXT        NOT NULL,
    trade_date    DATE,
    mode          TEXT        NOT NULL DEFAULT 'active',
    started_at    TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    finished_at   TIMESTAMPTZ,
    rows_written  INTEGER     NOT NULL DEFAULT 0,
    status        TEXT        NOT NULL DEFAULT 'running',
    detail        JSONB
);
CREATE INDEX IF NOT EXISTS ingestion_runs_started_idx ON public.ingestion_runs (started_at DESC);
CREATE INDEX IF NOT EXISTS ingestion_runs_target_idx ON public.ingestion_runs (target_table, trade_date);

-- 2. Provenance per baris pada broker_activity (kolom nullable, data lama tetap NULL = legacy).
ALTER TABLE public.broker_activity ADD COLUMN IF NOT EXISTS source VARCHAR(16);
ALTER TABLE public.broker_activity ADD COLUMN IF NOT EXISTS source_fetched_at TIMESTAMPTZ;
CREATE INDEX IF NOT EXISTS broker_activity_source_idx ON public.broker_activity (source, date);

-- 3. Sidecar provenance untuk tabel lain (broker_activity tetap memakai kolom di atas).
CREATE TABLE IF NOT EXISTS public.ingestion_provenance (
    table_name TEXT        NOT NULL,
    row_date   DATE        NOT NULL,
    row_key    TEXT        NOT NULL,
    source     TEXT        NOT NULL,
    fetched_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    detail     JSONB,
    PRIMARY KEY (table_name, row_date, row_key)
);
CREATE INDEX IF NOT EXISTS ingestion_provenance_source_idx ON public.ingestion_provenance (table_name, source, row_date);

COMMIT;
