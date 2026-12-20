-- 0007_ml_pit.sql
-- Point-in-time foundation: adjusted prices, availability ledger, dataset v2, universe coverage.
-- Additive, re-runnable. Nothing here touches SMtracker's tables.
BEGIN;

CREATE SCHEMA IF NOT EXISTS ml_pit;

-- 1. Adjusted price series, side by side with raw. Raw stays untouched in public.prices.
--    factor = cumulative product of splits/dividends with ex_date <= this bar's date,
--    so a bar is only adjusted by corporate actions that had already happened.
CREATE TABLE IF NOT EXISTS ml_pit.prices_adjusted (
    ticker          VARCHAR(10) NOT NULL,
    date            DATE        NOT NULL,
    open_raw        NUMERIC(18,4),
    high_raw        NUMERIC(18,4),
    low_raw         NUMERIC(18,4),
    close_raw       NUMERIC(18,4),
    volume_raw      BIGINT,
    value_raw       BIGINT,
    split_factor    NUMERIC(18,8) NOT NULL DEFAULT 1,   -- cumulative split multiplier
    dividend_factor NUMERIC(18,8) NOT NULL DEFAULT 1,   -- cumulative dividend multiplier
    adj_factor      NUMERIC(18,8) NOT NULL DEFAULT 1,   -- split_factor * dividend_factor
    open_adj        NUMERIC(18,4),
    high_adj        NUMERIC(18,4),
    low_adj         NUMERIC(18,4),
    close_adj       NUMERIC(18,4),
    volume_adj      BIGINT,
    actions_applied INTEGER     NOT NULL DEFAULT 0,
    built_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, date)
);
CREATE INDEX IF NOT EXISTS ml_pit_prices_adj_date_idx ON ml_pit.prices_adjusted (date);

-- 2. Availability ledger: when did we actually learn each row, per source and data date.
--    One row per (source, data_date). available_at is the honest earliest decision time.
CREATE TABLE IF NOT EXISTS ml_pit.availability (
    source          VARCHAR(32) NOT NULL,   -- prices | broker_flow | broker_activity | ksei_monthly
                                            -- | bae_monthly | t5_movements | mmd_features
    data_date       DATE        NOT NULL,
    available_at    DATE        NOT NULL,   -- honest: when the row could have been known
    rows_total      INTEGER     NOT NULL,
    rows_available  INTEGER     NOT NULL,   -- how many rows of that date were truly available by available_at
    lag_days        INTEGER     NOT NULL,   -- available_at - data_date
    basis           VARCHAR(64) NOT NULL,   -- fetched_at | published_at | ingested_at | bar_close
    estimated       BOOLEAN     NOT NULL DEFAULT FALSE,  -- available_at itself is modelled, not observed
    note            TEXT,
    built_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (source, data_date)
);

-- 3. Dataset v2: one row per (ticker, as_of_date). Only features computable from
--    rows whose available_at <= decision_time are populated; the rest stay NULL
--    and are counted in *_unavailable_flags.
CREATE TABLE IF NOT EXISTS ml_pit.dataset_v2 (
    ticker           VARCHAR(10) NOT NULL,
    as_of_date       DATE        NOT NULL,
    decision_time    TIMESTAMPTZ NOT NULL,   -- as_of_date 16:00 WIB (after close)
    feature_version  VARCHAR(20) NOT NULL DEFAULT 'pit_v2',
    -- F1 prices/technicals (adjusted series)
    ret_1d NUMERIC, ret_5d NUMERIC, ret_10d NUMERIC, ret_20d NUMERIC, ret_60d NUMERIC,
    rsi14 NUMERIC, mfi14 NUMERIC, cmf14 NUMERIC, atr14 NUMERIC, atr_pct NUMERIC,
    rvol20 NUMERIC, dist_ma20 NUMERIC, dist_ma50 NUMERIC, dist_ma200 NUMERIC,
    range_52w_pct NUMERIC, vwap_dist_180 NUMERIC, vol_node_hhi NUMERIC,
    -- F2 broker microstructure (availability-gated)
    net_ratio_top3 NUMERIC, net_ratio_top5 NUMERIC, broker_hhi NUMERIC, persistence_5d NUMERIC,
    foreign_net_pct_1d NUMERIC, foreign_net_pct_5d NUMERIC,
    retail_net_pct NUMERIC, institutional_net_pct NUMERIC, active_brokers_20d INTEGER,
    -- F3 foreign flow
    foreign_zscore NUMERIC, cum_foreign_5d NUMERIC, cum_foreign_20d NUMERIC, fp_score NUMERIC,
    -- F4 ownership (availability-gated)
    foreign_named_pct NUMERIC, foreign_hidden_pct NUMERIC, retail_pct NUMERIC,
    local_non_retail_pct NUMERIC, sid_change_mom INTEGER, sid_change_pct NUMERIC,
    t5_net_value_20d NUMERIC, free_float_pct NUMERIC, holder_hhi NUMERIC,
    ownership_as_of DATE,
    -- F5 macro
    ihsg_ret_5d NUMERIC, ihsg_ret_20d NUMERIC, ihsg_above_ma50 BOOLEAN,
    ihsg_above_ma200 BOOLEAN, market_state_ord SMALLINT,
    -- F6 setup geometry
    wyckoff_phase_ord SMALLINT, vcp_grade_ord SMALLINT,
    target_rr NUMERIC, tp_pct NUMERIC, sl_pct NUMERIC,
    -- F7 mmd
    mmd_retail_net_ratio NUMERIC, mmd_pearson_20d NUMERIC, mmd_partisipasi_asing NUMERIC,
    -- availability accounting
    broker_flow_unavailable BOOLEAN NOT NULL DEFAULT TRUE,
    ownership_unavailable   BOOLEAN NOT NULL DEFAULT TRUE,
    mmd_unavailable         BOOLEAN NOT NULL DEFAULT TRUE,
    actions_applied         INTEGER NOT NULL DEFAULT 0,
    built_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, as_of_date, feature_version)
);
CREATE INDEX IF NOT EXISTS ml_pit_dataset_v2_date_idx ON ml_pit.dataset_v2 (as_of_date);

-- 4. Universe coverage per period: proof that nothing was dropped by a top-N cap.
CREATE TABLE IF NOT EXISTS ml_pit.universe_coverage (
    period          VARCHAR(16) NOT NULL,   -- YYYY-MM
    tickers_traded  INTEGER NOT NULL,       -- issuers with >=1 tradable bar in the month
    tickers_priced  INTEGER NOT NULL,       -- issuers with any row in public.prices that month
    tickers_in_dataset INTEGER NOT NULL,    -- issuers that made it into dataset_v2
    delisted_included  INTEGER NOT NULL,    -- issuers whose last ever bar is inside/before this month
    coverage_pct    NUMERIC(6,2),
    built_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (period)
);

COMMIT;
