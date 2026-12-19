-- ====================================================================
-- Migration: 008_mmd_daily_features.sql
-- Description: Offline Materialization of Avenium MMD & Foreign Flow Features
-- Resolves: Cetak Biru Kuantitatif Avenium ML (Fase T0)
-- ====================================================================

CREATE SCHEMA IF NOT EXISTS terminal_engine;

CREATE TABLE IF NOT EXISTS terminal_engine.mmd_daily_features (
    ticker VARCHAR(20) NOT NULL,
    date_iso DATE NOT NULL,
    mmd_retail_net_ratio NUMERIC(10, 6) DEFAULT 0.0,
    mmd_pearson_20d NUMERIC(10, 6) DEFAULT 0.0,
    ff_partisipasi_asing NUMERIC(10, 6) DEFAULT 0.0,
    volume BIGINT DEFAULT 0,
    close NUMERIC(12, 2) DEFAULT 0.0,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (ticker, date_iso)
);

CREATE INDEX IF NOT EXISTS idx_mmd_feat_date ON terminal_engine.mmd_daily_features (date_iso);
CREATE INDEX IF NOT EXISTS idx_mmd_feat_ticker_date ON terminal_engine.mmd_daily_features (ticker, date_iso);
