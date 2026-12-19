-- ====================================================================
-- Migration: 004_ml_features.sql
-- Description: Point-in-Time Feature Store Table (F1-F6)
-- Resolves Blueprint POIN 2: Point-in-time features with strict anti-leakage
-- ====================================================================

CREATE TABLE IF NOT EXISTS public.ml_features (
    ticker VARCHAR(10) NOT NULL,
    as_of_date DATE NOT NULL,
    feature_version VARCHAR(20) NOT NULL DEFAULT 'v2.0',

    -- F1 Harga/Volume & Teknikal
    ret_1d NUMERIC,
    ret_5d NUMERIC,
    ret_10d NUMERIC,
    ret_20d NUMERIC,
    ret_60d NUMERIC,
    rsi14 NUMERIC,
    mfi14 NUMERIC,
    cmf14 NUMERIC,
    atr14 NUMERIC,
    atr_pct NUMERIC,
    rvol20 NUMERIC,
    dist_ma20 NUMERIC,
    dist_ma50 NUMERIC,
    dist_ma200 NUMERIC,
    range_52w_pct NUMERIC,
    vwap_dist_180 NUMERIC,
    vol_node_hhi NUMERIC,

    -- F2 Broker Microstructure (Canonical Broker Taxonomy)
    net_ratio_top3 NUMERIC,
    net_ratio_top5 NUMERIC,
    broker_hhi NUMERIC,
    persistence_5d NUMERIC,
    foreign_net_pct_1d NUMERIC,
    foreign_net_pct_5d NUMERIC,
    retail_net_pct NUMERIC,
    institutional_net_pct NUMERIC,
    active_brokers_20d INTEGER,

    -- F3 Foreign Flow & Smart Money
    foreign_zscore NUMERIC,
    cum_foreign_5d NUMERIC,
    cum_foreign_20d NUMERIC,
    hmm_state_acc_prob NUMERIC,
    hmm_state_dist_prob NUMERIC,
    fp_score NUMERIC,

    -- F4 Kepemilikan KSEI (Point-in-Time: published_at <= as_of_date)
    foreign_named_pct NUMERIC,
    foreign_hidden_pct NUMERIC,
    retail_pct NUMERIC,
    local_non_retail_pct NUMERIC,
    sid_change_mom INTEGER,
    sid_change_pct NUMERIC,
    t5_net_value_20d NUMERIC,
    free_float_pct NUMERIC,
    holder_hhi NUMERIC,
    ownership_as_of DATE,

    -- F5 Makro & Sektor (IHSG Composite)
    ihsg_ret_5d NUMERIC,
    ihsg_ret_20d NUMERIC,
    ihsg_above_ma50 BOOLEAN,
    ihsg_above_ma200 BOOLEAN,
    market_state_ord SMALLINT,

    -- F6 Setup/Risk Geometry
    wyckoff_phase_ord SMALLINT,
    vcp_grade_ord SMALLINT,
    target_rr NUMERIC,
    tp_pct NUMERIC,
    sl_pct NUMERIC,

    -- Data Quality Indicators (C5)
    ownership_is_missing BOOLEAN DEFAULT FALSE,
    broker_flow_is_missing BOOLEAN DEFAULT FALSE,

    created_at TIMESTAMP WITHOUT TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMP WITHOUT TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (ticker, as_of_date, feature_version)
);

CREATE INDEX IF NOT EXISTS idx_ml_features_date ON public.ml_features (as_of_date);
CREATE INDEX IF NOT EXISTS idx_ml_features_version ON public.ml_features (feature_version);
