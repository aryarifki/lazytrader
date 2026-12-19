-- ====================================================================
-- Migration: 009_ml_features_mmd.sql
-- Description: Add Avenium MMD and Foreign Participation Features to public.ml_features
-- Resolves: Cetak Biru Kuantitatif Avenium ML (Fase T1 & T2)
-- ====================================================================

ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS mmd_retail_net_ratio NUMERIC;
ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS mmd_pearson_20d NUMERIC;
ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS mmd_partisipasi_asing NUMERIC;
ALTER TABLE public.ml_features ADD COLUMN IF NOT EXISTS mmd_is_missing BOOLEAN DEFAULT TRUE;

CREATE INDEX IF NOT EXISTS idx_ml_features_mmd_missing ON public.ml_features (mmd_is_missing);
