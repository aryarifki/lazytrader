-- ====================================================================
-- Migration: 005_ml_registries.sql
-- Description: Machine Learning Feature and Model Catalogs
-- Resolves Blueprint POIN 4: Model Registry, Feature Registry, and Lifecycle
-- ====================================================================

-- 1. Feature Registry
CREATE TABLE IF NOT EXISTS public.ml_feature_registry (
    feature_name VARCHAR(50) PRIMARY KEY,
    group_name VARCHAR(20) NOT NULL,
    source_table VARCHAR(50) NOT NULL,
    owner VARCHAR(30) NOT NULL,
    freshness_sla_hours INTEGER DEFAULT 24,
    null_threshold NUMERIC(5,4) DEFAULT 0.10,
    psi_threshold NUMERIC(5,4) DEFAULT 0.20,
    description TEXT,
    is_active BOOLEAN DEFAULT TRUE,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_ml_feature_reg_group ON public.ml_feature_registry (group_name);
CREATE INDEX IF NOT EXISTS idx_ml_feature_reg_active ON public.ml_feature_registry (is_active);

-- 2. Model Registry
CREATE TABLE IF NOT EXISTS public.ml_model_registry (
    version VARCHAR(50) PRIMARY KEY,
    trained_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    feature_version VARCHAR(20) DEFAULT 'fs_v1',
    train_rows INTEGER NOT NULL,
    oos_rows INTEGER NOT NULL,
    metrics JSONB NOT NULL,
    gate_status VARCHAR(20) NOT NULL,
    artifact_path TEXT,
    is_active BOOLEAN DEFAULT FALSE,
    notes TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_ml_model_registry_gate ON public.ml_model_registry (gate_status);
CREATE INDEX IF NOT EXISTS idx_ml_model_registry_active ON public.ml_model_registry (is_active);

-- Seed Canonical Features in Feature Registry
INSERT INTO public.ml_feature_registry (
    feature_name, group_name, source_table, owner, freshness_sla_hours, null_threshold, psi_threshold, description, is_active
) VALUES
    ('atr14', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Average True Range 14 periode', TRUE),
    ('atr_pct', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Rasio ATR14 terhadap harga penutupan', TRUE),
    ('cmf14', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Chaikin Money Flow 14 periode', TRUE),
    ('dist_ma20', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Persentase jarak harga terhadap MA20', TRUE),
    ('dist_ma200', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Persentase jarak harga terhadap MA200', TRUE),
    ('dist_ma50', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Persentase jarak harga terhadap MA50', TRUE),
    ('mfi14', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Money Flow Index 14 periode berbasis typical price dan volume', TRUE),
    ('range_52w_pct', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Posisi harga saat ini di rentang 52 minggu (0-100%)', TRUE),
    ('ret_10d', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Return penutupan 10 hari t-1 terhadap t-11', TRUE),
    ('ret_1d', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Return penutupan 1 hari t-1 terhadap t-2', TRUE),
    ('ret_20d', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Return penutupan 20 hari t-1 terhadap t-21', TRUE),
    ('ret_5d', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Return penutupan 5 hari t-1 terhadap t-6', TRUE),
    ('ret_60d', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Return penutupan 60 hari t-1 terhadap t-61', TRUE),
    ('rsi14', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Relative Strength Index 14 periode berbasis harga penutupan', TRUE),
    ('rvol20', 'F1', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Relative Volume rasio volume t-1 terhadap rata-rata 20 hari', TRUE),
    ('vol_node_hhi', 'F1', 'stock_volume_price_nodes', 'investowl', 24, 0.1000, 0.2000, 'Konsentrasi volume pada node harga dominan', TRUE),
    ('vwap_dist_180', 'F1', 'prices', 'investowl', 24, 0.1000, 0.2000, 'Jarak persentase harga terhadap VWAP 180 hari akumulasi bandar', TRUE),
    ('active_brokers_20d', 'F2', 'broker_activity', 'smtracker', 24, 0.1000, 0.2000, 'Jumlah broker aktif dalam 20 hari perdagangan', TRUE),
    ('broker_flow_is_missing', 'F2', 'broker_activity', 'SMtracker', 24, 0.2000, 0.2000, 'Indikator missingness data broker flow', TRUE),
    ('broker_hhi', 'F2', 'broker_activity', 'smtracker', 24, 0.1000, 0.2000, 'Herfindahl-Hirschman Index konsentrasi partisipasi broker', TRUE),
    ('cum_foreign_20d', 'F2', 'analytics_foreign_flow', 'smtracker', 24, 0.1000, 0.2000, 'Kumulatif nilai aliran dana asing 20 hari', TRUE),
    ('cum_foreign_5d', 'F2', 'analytics_foreign_flow', 'smtracker', 24, 0.1000, 0.2000, 'Kumulatif nilai aliran dana asing 5 hari', TRUE),
    ('foreign_net_pct_1d', 'F2', 'broker_flow', 'avenium', 24, 0.1000, 0.2000, 'Persentase net flow asing harian terhadap nilai transaksi', TRUE),
    ('foreign_net_pct_5d', 'F2', 'broker_flow', 'avenium', 24, 0.1000, 0.2000, 'Persentase net flow asing 5 hari terhadap total transaksi', TRUE),
    ('foreign_zscore', 'F2', 'analytics_foreign_flow', 'smtracker', 24, 0.1000, 0.2000, 'Z-score aliran dana asing terhadap rata-rata dan deviasi standar', TRUE),
    ('institutional_net_pct', 'F2', 'broker_activity', 'smtracker', 24, 0.1000, 0.2000, 'Persentase net partisipasi broker institusi', TRUE),
    ('net_ratio_top3', 'F2', 'broker_activity', 'smtracker', 24, 0.1000, 0.2000, 'Rasio akumulasi bersih top 3 broker terhadap total volume', TRUE),
    ('net_ratio_top5', 'F2', 'broker_activity', 'smtracker', 24, 0.1000, 0.2000, 'Rasio akumulasi bersih top 5 broker terhadap total volume', TRUE),
    ('persistence_5d', 'F2', 'broker_activity', 'smtracker', 24, 0.1000, 0.2000, 'Persistensi akumulasi broker top 5 hari berturut-turut', TRUE),
    ('retail_net_pct', 'F2', 'broker_activity', 'smtracker', 24, 0.1000, 0.2000, 'Persentase net partisipasi broker ritel murni', TRUE),
    ('fp_score', 'F3', 'analytics_daily_signals', 'avenium', 24, 0.1000, 0.2000, 'Foreign-Participating Bandarmology composite score', TRUE),
    ('foreign_hidden_pct', 'F4', 'monthly_ownership_metrics', 'smtracker', 720, 0.1000, 0.2000, 'Persentase estimasi kepemilikan asing tersembunyi lewat nominee lokal', TRUE),
    ('foreign_named_pct', 'F4', 'monthly_ownership_metrics', 'smtracker', 720, 0.1000, 0.2000, 'Persentase kepemilikan investor asing terdaftar KSEI', TRUE),
    ('free_float_pct', 'F4', 'monthly_ownership_metrics', 'smtracker', 720, 0.1000, 0.2000, 'Persentase free float saham publik', TRUE),
    ('holder_hhi', 'F4', 'monthly_ownership_metrics', 'smtracker', 720, 0.1000, 0.2000, 'Konsentrasi kepemilikan pemegang saham KSEI (HHI)', TRUE),
    ('local_non_retail_pct', 'F4', 'monthly_ownership_metrics', 'smtracker', 720, 0.1000, 0.2000, 'Persentase kepemilikan institusi lokal non-ritel', TRUE),
    ('ownership_is_missing', 'F4', 'monthly_ownership_metrics', 'SMtracker', 24, 0.2000, 0.2000, 'Indikator missingness data KSEI ownership', TRUE),
    ('retail_pct', 'F4', 'monthly_ownership_metrics', 'smtracker', 720, 0.1000, 0.2000, 'Persentase kepemilikan investor ritel individu KSEI', TRUE),
    ('sid_change_mom', 'F4', 'monthly_ownership_metrics', 'smtracker', 720, 0.1000, 0.2000, 'Perubahan mutlak jumlah SID investor bulan ke bulan', TRUE),
    ('sid_change_pct', 'F4', 'monthly_ownership_metrics', 'smtracker', 720, 0.1000, 0.2000, 'Persentase pertumbuhan jumlah SID investor', TRUE),
    ('t5_net_value_20d', 'F4', 'ownership_staging', 'smtracker', 24, 0.1000, 0.2000, 'Net pergerakan kepemilikan pemegang saham top 5 dalam 20 hari', TRUE),
    ('ihsg_ret_20d', 'F5', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Return 20 hari IHSG makro', TRUE),
    ('ihsg_ret_5d', 'F5', 'prices', 'smtracker', 24, 0.1000, 0.2000, 'Return 5 hari IHSG makro', TRUE),
    ('market_state_ord', 'F5', 'analytics_daily_signals', 'smtracker', 24, 0.1000, 0.2000, 'Rezim pasar makro ordinal (0=NORMAL, 1=WARNING, 2=CRASH)', TRUE),
    ('vcp_grade_ord', 'F5', 'analytics_daily_signals', 'smtracker', 24, 0.1000, 0.2000, 'Kualitas pola Volatility Contraction Pattern ordinal (0-3)', TRUE),
    ('wyckoff_phase_ord', 'F5', 'analytics_daily_signals', 'smtracker', 24, 0.1000, 0.2000, 'Fase Wyckoff ordinal (0=NONE, 1=A, 2=B, 3=C, 4=D, 5=E)', TRUE),
    ('sl_pct', 'F6', 'signals', 'smtracker', 24, 0.1000, 0.2000, 'Persentase batas Stop Loss dari harga entry', TRUE),
    ('target_rr', 'F6', 'signals', 'smtracker', 24, 0.1000, 0.2000, 'Rasio Risk/Reward dari setup sinyal', TRUE),
    ('tp_pct', 'F6', 'signals', 'smtracker', 24, 0.1000, 0.2000, 'Persentase target Take Profit dari harga entry', TRUE)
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
