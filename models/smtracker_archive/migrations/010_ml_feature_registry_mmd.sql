-- ====================================================================
-- Migration: 010_ml_feature_registry_mmd.sql
-- Description: Register 4 Avenium MMD features (F7) in ml_feature_registry
-- ====================================================================

INSERT INTO public.ml_feature_registry (
    feature_name, group_name, source_table, owner, freshness_sla_hours,
    null_threshold, psi_threshold, description, is_active
) VALUES
    ('mmd_retail_net_ratio', 'F7', 'mmd_daily_features', 'avenium', 24, 0.1000, 0.2000, 'Rasio net beli/jual broker ritel terhadap volume MMD Avenium', TRUE),
    ('mmd_pearson_20d', 'F7', 'mmd_daily_features', 'avenium', 24, 0.1000, 0.2000, 'Korelasi Pearson 20 hari aliran ritel/institusi terhadap return harga', TRUE),
    ('mmd_partisipasi_asing', 'F7', 'mmd_daily_features', 'avenium', 24, 0.1000, 0.2000, 'Partisipasi asing harian dari terminal MMD Avenium (0-1)', TRUE),
    ('mmd_is_missing', 'F7', 'mmd_daily_features', 'avenium', 24, 0.2000, 0.2000, 'Indikator missingness fitur MMD Avenium', TRUE)
ON CONFLICT (feature_name) DO UPDATE SET
    group_name = EXCLUDED.group_name,
    source_table = EXCLUDED.source_table,
    owner = EXCLUDED.owner,
    freshness_sla_hours = EXCLUDED.freshness_sla_hours,
    null_threshold = EXCLUDED.null_threshold,
    psi_threshold = EXCLUDED.psi_threshold,
    description = EXCLUDED.description,
    is_active = EXCLUDED.is_active,
    updated_at = CURRENT_TIMESTAMP;
