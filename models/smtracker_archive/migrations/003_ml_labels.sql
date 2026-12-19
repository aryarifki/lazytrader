-- ====================================================================
-- Migration: 003_ml_labels.sql
-- Description: Triple-Barrier Labeling Table (Marcos López de Prado AFML Ch. 3-4)
-- Resolves Blueprint POIN 1: Symmetric volatility barriers and sample uniqueness
-- ====================================================================

CREATE TABLE IF NOT EXISTS public.ml_labels (
    signal_id VARCHAR(50) PRIMARY KEY,
    ticker VARCHAR(10) NOT NULL,
    signal_date DATE NOT NULL,
    entry_price NUMERIC NOT NULL,
    atr14 NUMERIC NOT NULL,
    atr14_pct NUMERIC NOT NULL,
    barrier_k NUMERIC NOT NULL DEFAULT 1.5,
    upper_barrier NUMERIC NOT NULL,
    lower_barrier NUMERIC NOT NULL,
    t1_date DATE NOT NULL,
    days_to_t1 INTEGER NOT NULL,
    label_barrier SMALLINT,
    touch_type VARCHAR(20) NOT NULL,
    label_meta SMALLINT,
    return_1d NUMERIC,
    return_3d NUMERIC,
    return_5d NUMERIC,
    return_10d NUMERIC,
    return_20d NUMERIC,
    label_excess_5d NUMERIC,
    label_excess_10d NUMERIC,
    label_excess_20d NUMERIC,
    target_mfe NUMERIC,
    target_mae NUMERIC,
    uniqueness NUMERIC NOT NULL,
    label_version VARCHAR(20) NOT NULL DEFAULT 'v2.0',
    created_at TIMESTAMP WITHOUT TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITHOUT TIME ZONE DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_ml_labels_ticker ON public.ml_labels (ticker);
CREATE INDEX IF NOT EXISTS idx_ml_labels_date ON public.ml_labels (signal_date);
CREATE INDEX IF NOT EXISTS idx_ml_labels_barrier ON public.ml_labels (label_barrier);
CREATE INDEX IF NOT EXISTS idx_ml_labels_touch ON public.ml_labels (touch_type);
CREATE INDEX IF NOT EXISTS idx_ml_labels_version ON public.ml_labels (label_version);
