-- 0004_ownership_staging.sql
-- DDL skema ownership_staging identik dengan SMtracker src/idx_bandarmology/ownership_staging.py (Tahap 5).
-- Idempoten: CREATE IF NOT EXISTS / CREATE OR REPLACE. Tidak menyentuh tabel public inti.
BEGIN;

CREATE SCHEMA IF NOT EXISTS ownership_staging;

CREATE TABLE IF NOT EXISTS ownership_staging.ingest_runs (
    batch_id UUID PRIMARY KEY,
    source TEXT NOT NULL,
    started_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    finished_at TIMESTAMPTZ,
    tickers INTEGER NOT NULL DEFAULT 0,
    periods INTEGER NOT NULL DEFAULT 0,
    holders INTEGER NOT NULL DEFAULT 0,
    status TEXT NOT NULL DEFAULT 'running',
    notes TEXT
);

CREATE TABLE IF NOT EXISTS ownership_staging.periods (
    ticker TEXT NOT NULL,
    company_id BIGINT NOT NULL,
    report_date DATE NOT NULL,
    report_date_label TEXT,
    holder_total_shares NUMERIC(24, 0),
    holder_total_pct NUMERIC(12, 6),
    holder_count INTEGER NOT NULL,
    first_available_date DATE,
    last_available_date DATE,
    source TEXT NOT NULL,
    source_endpoint TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, report_date)
);

CREATE TABLE IF NOT EXISTS ownership_staging.holders (
    ticker TEXT NOT NULL,
    report_date DATE NOT NULL,
    investor_id BIGINT NOT NULL,
    name TEXT NOT NULL,
    investor_type TEXT,
    classification TEXT,
    location TEXT,
    nationality TEXT,
    domicile TEXT,
    pct NUMERIC(12, 6),
    total_shares NUMERIC(24, 0),
    scrip NUMERIC(24, 0),
    scripless NUMERIC(24, 0),
    previous_total_shares NUMERIC(24, 0),
    previous_pct NUMERIC(12, 6),
    change_shares NUMERIC(24, 0),
    change_pct NUMERIC(12, 6),
    change_scrip NUMERIC(24, 0),
    change_scripless NUMERIC(24, 0),
    source TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, report_date, investor_id),
    FOREIGN KEY (ticker, report_date)
        REFERENCES ownership_staging.periods (ticker, report_date) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS ownership_staging.holder_aliases (
    alias_norm TEXT PRIMARY KEY,
    canonical_norm TEXT NOT NULL,
    confidence NUMERIC(4, 3) NOT NULL DEFAULT 1.000
        CHECK (confidence > 0 AND confidence <= 1),
    reviewed_by TEXT NOT NULL,
    notes TEXT,
    source TEXT NOT NULL DEFAULT 'manual_review',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS holders_investor_idx
    ON ownership_staging.holders (investor_id);
CREATE INDEX IF NOT EXISTS holders_name_idx
    ON ownership_staging.holders (name);
CREATE INDEX IF NOT EXISTS holder_aliases_canonical_idx
    ON ownership_staging.holder_aliases (canonical_norm);
CREATE INDEX IF NOT EXISTS periods_report_date_idx
    ON ownership_staging.periods (report_date);

-- Family/provenance fields for the widened backfill. Existing holder runs keep
-- the default family so the original ingest remains backward compatible.
ALTER TABLE ownership_staging.ingest_runs
    ADD COLUMN IF NOT EXISTS family TEXT NOT NULL DEFAULT 'holders';
ALTER TABLE ownership_staging.ingest_runs
    ADD COLUMN IF NOT EXISTS rows_written INTEGER NOT NULL DEFAULT 0;
ALTER TABLE ownership_staging.ingest_runs
    ADD COLUMN IF NOT EXISTS args JSONB;

CREATE TABLE IF NOT EXISTS ownership_staging.company_meta (
    ticker TEXT PRIMARY KEY,
    company_id BIGINT,
    name TEXT,
    exchange TEXT,
    sector TEXT,
    sub_sector TEXT,
    status TEXT,
    country TEXT,
    source_updated_at TEXT,
    source TEXT NOT NULL,
    source_endpoint TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS ownership_staging.composition_periods (
    ticker TEXT NOT NULL,
    report_date DATE NOT NULL,
    total_shares NUMERIC(24, 0),
    total_scrip NUMERIC(24, 0),
    total_scripless NUMERIC(24, 0),
    scrip_pct NUMERIC(12, 6),
    scripless_pct NUMERIC(12, 6),
    previous_report_date DATE,
    first_available_date DATE,
    last_available_date DATE,
    source TEXT NOT NULL,
    source_endpoint TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, report_date)
);

CREATE TABLE IF NOT EXISTS ownership_staging.composition_items (
    ticker TEXT NOT NULL,
    report_date DATE NOT NULL,
    position INTEGER NOT NULL,
    label TEXT NOT NULL,
    item_kind TEXT NOT NULL,
    shares NUMERIC(24, 0),
    pct NUMERIC(12, 6),
    previous_shares NUMERIC(24, 0),
    previous_pct NUMERIC(12, 6),
    color_light TEXT,
    color_dark TEXT,
    source TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (ticker, report_date, position),
    FOREIGN KEY (ticker, report_date)
        REFERENCES ownership_staging.composition_periods (ticker, report_date)
        ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS ownership_staging.ownership_chart_snapshots (
    ticker TEXT NOT NULL,
    value_year INTEGER NOT NULL,
    shareholder_type TEXT NOT NULL DEFAULT 'all',
    last_update TEXT,
    first_available_date DATE,
    last_available_date DATE,
    source TEXT NOT NULL,
    source_endpoint TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, value_year)
);

CREATE TABLE IF NOT EXISTS ownership_staging.ownership_chart_points (
    ticker TEXT NOT NULL,
    value_year INTEGER NOT NULL,
    point_date DATE NOT NULL,
    label TEXT,
    category TEXT NOT NULL,
    pct NUMERIC(12, 6),
    shares NUMERIC(24, 0),
    total_shares NUMERIC(24, 0),
    total_pct NUMERIC(12, 6),
    source TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (ticker, value_year, point_date, category),
    FOREIGN KEY (ticker, value_year)
        REFERENCES ownership_staging.ownership_chart_snapshots (ticker, value_year)
        ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS ownership_staging.majorholder_movements (
    ticker TEXT NOT NULL,
    movement_id TEXT NOT NULL,
    movement_date DATE NOT NULL,
    name TEXT NOT NULL,
    symbol TEXT,
    previous_shares NUMERIC(24, 0),
    previous_pct NUMERIC(12, 6),
    current_shares NUMERIC(24, 0),
    current_pct NUMERIC(12, 6),
    change_shares NUMERIC(24, 0),
    change_pct NUMERIC(12, 6),
    action_type TEXT,
    nationality TEXT,
    broker_code TEXT,
    broker_group TEXT,
    price NUMERIC(24, 6),
    value NUMERIC(24, 0),
    is_estimated_price BOOLEAN,
    data_source_label TEXT,
    data_source_type TEXT,
    badges JSONB,
    source TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, movement_id, movement_date)
);

CREATE TABLE IF NOT EXISTS ownership_staging.ubo_snapshots (
    ticker TEXT NOT NULL,
    from_report_date DATE NOT NULL,
    to_report_date DATE NOT NULL,
    source TEXT NOT NULL,
    source_endpoint TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, from_report_date, to_report_date)
);

CREATE TABLE IF NOT EXISTS ownership_staging.ubo_owners (
    ticker TEXT NOT NULL,
    from_report_date DATE NOT NULL,
    to_report_date DATE NOT NULL,
    name TEXT NOT NULL,
    pct_to NUMERIC(12, 6),
    pct_from NUMERIC(12, 6),
    subholdings JSONB,
    source TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (ticker, from_report_date, to_report_date, name),
    FOREIGN KEY (ticker, from_report_date, to_report_date)
        REFERENCES ownership_staging.ubo_snapshots (ticker, from_report_date, to_report_date)
        ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS ownership_staging.backfill_state (
    family TEXT NOT NULL,
    ticker TEXT NOT NULL,
    period_key TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL,
    attempts INTEGER NOT NULL DEFAULT 0,
    last_error TEXT,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (family, ticker, period_key)
);

CREATE INDEX IF NOT EXISTS composition_items_label_idx
    ON ownership_staging.composition_items (label);
CREATE INDEX IF NOT EXISTS chart_points_date_idx
    ON ownership_staging.ownership_chart_points (point_date);
CREATE INDEX IF NOT EXISTS majorholder_date_idx
    ON ownership_staging.majorholder_movements (movement_date);
CREATE INDEX IF NOT EXISTS backfill_state_status_idx
    ON ownership_staging.backfill_state (family, status);

-- Reverse index over the source-backed holder snapshots. Derived, not synthesized:
-- it exposes exactly the staged holder rows, with period provenance.
CREATE OR REPLACE VIEW ownership_staging.investor_holdings AS
SELECT
    h.name,
    h.ticker,
    p.report_date,
    h.pct,
    h.total_shares,
    h.scrip,
    h.scripless,
    h.classification,
    h.nationality,
    h.source,
    h.fetched_at
FROM ownership_staging.holders h
JOIN ownership_staging.periods p
  ON p.ticker = h.ticker AND p.report_date = h.report_date;

CREATE OR REPLACE VIEW ownership_staging.investor_index AS
SELECT name, COUNT(DISTINCT ticker) AS ticker_count, SUM(total_shares) AS total_shares
FROM ownership_staging.investor_holdings
GROUP BY name;

-- 1. Normalized Composition View (Resolves broken total_shares=1 in Exodus)
CREATE OR REPLACE VIEW ownership_staging.v_composition_normalized AS
SELECT 
    ci.ticker,
    ci.report_date,
    ci.position,
    ci.label,
    ci.item_kind,
    ci.shares,
    ci.pct AS raw_pct,
    CASE 
        WHEN cp.total_shares IS NOT NULL AND cp.total_shares > 1 THEN ci.pct
        WHEN cs.listed_shares IS NOT NULL AND cs.listed_shares > 0 THEN 
            ROUND((ci.shares / cs.listed_shares) * 100.0, 4)
        ELSE ci.pct
    END AS normalized_pct,
    COALESCE(NULLIF(cp.total_shares, 1), cs.listed_shares) AS effective_total_shares,
    ci.color_light,
    ci.color_dark,
    ci.source,
    ci.fetched_at
FROM ownership_staging.composition_items ci
JOIN ownership_staging.composition_periods cp
  ON cp.ticker = ci.ticker AND cp.report_date = ci.report_date
LEFT JOIN public.company_shares cs
  ON cs.ticker = ci.ticker;

-- 2. Explorer: Big Player Menambah Porsi Bulan Ini
CREATE OR REPLACE VIEW ownership_staging.v_explorer_naik_porsi AS
SELECT 
    h.ticker,
    h.report_date,
    SUM(COALESCE(h.change_pct, 0)) AS total_pct_change,
    SUM(COALESCE(h.change_shares, 0)) AS total_shares_change,
    COUNT(h.investor_id) AS increasing_holders_count
FROM ownership_staging.holders h
WHERE h.change_pct > 0.0
GROUP BY h.ticker, h.report_date
HAVING SUM(COALESCE(h.change_pct, 0)) > 0.1;

-- 3. Explorer: Masuknya Big Player Baru Bulan Ini
CREATE OR REPLACE VIEW ownership_staging.v_explorer_baru AS
SELECT 
    h.ticker,
    h.report_date,
    h.name AS new_holder_name,
    h.pct AS new_holder_pct,
    h.total_shares AS new_holder_shares,
    h.classification,
    h.nationality
FROM ownership_staging.holders h
WHERE (h.previous_pct IS NULL OR h.previous_pct = 0 OR h.previous_total_shares IS NULL OR h.previous_total_shares = 0)
  AND h.pct >= 1.0;

-- 4. Explorer: Pemegang Saham Mayoritas Menambah Porsi
CREATE OR REPLACE VIEW ownership_staging.v_explorer_mayoritas AS
SELECT 
    h.ticker,
    h.report_date,
    h.name AS majority_holder_name,
    h.pct AS current_pct,
    h.previous_pct,
    h.change_pct,
    h.change_shares
FROM ownership_staging.holders h
WHERE h.pct >= 10.0
  AND h.previous_pct IS NOT NULL 
  AND h.previous_pct > 0
  AND h.change_pct > 0.0;

-- 5. Explorer: Kepemilikan Foreign Meningkat >= 0.1 pp
CREATE OR REPLACE VIEW ownership_staging.v_explorer_foreign_naik AS
WITH foreign_ranks AS (
    SELECT 
        ticker,
        point_date,
        pct AS foreign_pct,
        LAG(pct) OVER (PARTITION BY ticker ORDER BY point_date) AS prev_foreign_pct
    FROM ownership_staging.ownership_chart_points
    WHERE category = 'Foreign'
)
SELECT 
    ticker,
    point_date,
    foreign_pct,
    prev_foreign_pct,
    (foreign_pct - prev_foreign_pct) AS foreign_pct_change
FROM foreign_ranks
WHERE (foreign_pct - prev_foreign_pct) >= 0.1;

-- 6. Explorer: Foreign Akumulasi 3 Bulan Beruntun
CREATE OR REPLACE VIEW ownership_staging.v_explorer_foreign_3bulan AS
WITH foreign_series AS (
    SELECT 
        ticker,
        point_date,
        pct AS p0,
        LAG(pct, 1) OVER (PARTITION BY ticker ORDER BY point_date) AS p1,
        LAG(pct, 2) OVER (PARTITION BY ticker ORDER BY point_date) AS p2,
        LAG(pct, 3) OVER (PARTITION BY ticker ORDER BY point_date) AS p3
    FROM ownership_staging.ownership_chart_points
    WHERE category = 'Foreign'
)
SELECT 
    ticker,
    point_date,
    p0 AS current_foreign_pct,
    p1 AS m1_foreign_pct,
    p2 AS m2_foreign_pct,
    p3 AS m3_foreign_pct,
    (p0 - p3) AS total_3m_change
FROM foreign_series
WHERE p3 IS NOT NULL 
  AND p0 > p1 
  AND p1 > p2 
  AND p2 > p3;

-- 7. Explorer: Pembelian Aktif Majorholder Sebulan Terakhir
CREATE OR REPLACE VIEW ownership_staging.v_explorer_aktif_beli AS
SELECT 
    ticker,
    name AS buyer_name,
    COUNT(*) AS buy_transactions_count,
    SUM(COALESCE(value, 0)) AS total_buy_value,
    SUM(COALESCE(change_shares, 0)) AS total_buy_shares,
    MAX(movement_date) AS last_buy_date
FROM ownership_staging.majorholder_movements
WHERE action_type = 'BUY'
  AND movement_date >= (CURRENT_DATE - INTERVAL '30 days')
GROUP BY ticker, name
HAVING COUNT(*) >= 2;

-- 8. Explorer: Emiten Buyback Bulan Ini
CREATE OR REPLACE VIEW ownership_staging.v_explorer_buyback AS
SELECT 
    h.ticker,
    h.report_date,
    h.name AS treasury_holder_name,
    h.pct AS treasury_pct,
    h.change_pct,
    h.change_shares
FROM ownership_staging.holders h
WHERE (h.name ILIKE '%TREASURY%' OR h.name ILIKE '%BUYBACK%' OR h.name ILIKE '%SAHAM TERCATAT KEMBALI%')
   OR (h.classification ILIKE '%TREASURY%');

-- 9. Explorer: Investor Aktif Sebulan Terakhir
CREATE OR REPLACE VIEW ownership_staging.v_explorer_investor_aktif AS
SELECT 
    name AS investor_name,
    COUNT(DISTINCT ticker) AS tickers_traded_count,
    COUNT(*) AS transactions_count,
    SUM(CASE WHEN action_type = 'BUY' THEN COALESCE(value, 0) ELSE -COALESCE(value, 0) END) AS net_value,
    SUM(CASE WHEN action_type = 'BUY' THEN 1 ELSE 0 END) AS buy_count,
    SUM(CASE WHEN action_type = 'SELL' THEN 1 ELSE 0 END) AS sell_count,
    MAX(movement_date) AS last_transaction_date
FROM ownership_staging.majorholder_movements
WHERE movement_date >= (CURRENT_DATE - INTERVAL '30 days')
GROUP BY name
HAVING COUNT(*) >= 5;

-- 10. Explorer: Investor Menambah Porsi >= Rp5 Miliar Sebulan Terakhir
CREATE OR REPLACE VIEW ownership_staging.v_explorer_investor_nambah AS
SELECT 
    name AS investor_name,
    COUNT(DISTINCT ticker) AS tickers_bought_count,
    COUNT(*) AS buy_transactions_count,
    SUM(COALESCE(value, 0)) AS total_buy_value,
    MAX(movement_date) AS last_buy_date
FROM ownership_staging.majorholder_movements
WHERE action_type = 'BUY'
  AND movement_date >= (CURRENT_DATE - INTERVAL '30 days')
GROUP BY name
HAVING SUM(COALESCE(value, 0)) >= 5000000000;

-- 11. Conglomerate Groups & Dynamic Members
CREATE TABLE IF NOT EXISTS ownership_staging.stockbit_conglomerate_catalogs (
    catalog_id text,
    catalog_code text PRIMARY KEY,
    catalog_name text NOT NULL,
    slug text NOT NULL UNIQUE,
    logo_url text,
    catalog_desc text,
    sort_order integer DEFAULT 0,
    is_active boolean DEFAULT true,
    member_count integer DEFAULT 0,
    synced_at timestamptz DEFAULT now()
);

CREATE TABLE IF NOT EXISTS ownership_staging.stockbit_conglomerate_members (
    catalog_code text REFERENCES ownership_staging.stockbit_conglomerate_catalogs(catalog_code) ON DELETE CASCADE,
    ticker text NOT NULL,
    company_id text,
    company_name text,
    last_price numeric,
    market_cap numeric,
    icon_url text,
    updated_at timestamptz DEFAULT now(),
    PRIMARY KEY (catalog_code, ticker)
);

CREATE TABLE IF NOT EXISTS ownership_staging.conglomerate_groups (
    slug text PRIMARY KEY,
    name text NOT NULL,
    hub_entity text,
    description text,
    patterns text[],
    logo_url text,
    catalog_code text
);

ALTER TABLE ownership_staging.conglomerate_groups ADD COLUMN IF NOT EXISTS logo_url text;
ALTER TABLE ownership_staging.conglomerate_groups ADD COLUMN IF NOT EXISTS catalog_code text;

CREATE OR REPLACE VIEW ownership_staging.v_conglomerate_members AS
WITH manual_members AS (
    SELECT 
        lower(regexp_replace(g.group_name, '[^a-zA-Z0-9]+', '-', 'g')) AS group_slug,
        COALESCE(cg.name, g.group_name) AS group_name,
        m.ticker,
        'curated_baseline' AS match_source
    FROM ct_baseline.groups g
    JOIN ct_baseline.group_members m ON m.group_name = g.group_name
    LEFT JOIN ownership_staging.conglomerate_groups cg 
      ON cg.slug = lower(regexp_replace(g.group_name, '[^a-zA-Z0-9]+', '-', 'g'))
),
ubo_matches AS (
    SELECT 
        cg.slug AS group_slug,
        cg.name AS group_name,
        u.ticker,
        'ubo_match' AS match_source
    FROM ownership_staging.conglomerate_groups cg
    CROSS JOIN LATERAL (
        SELECT DISTINCT ticker
        FROM ownership_staging.ubo_owners uo
        WHERE EXISTS (
            SELECT 1 FROM unnest(cg.patterns) pat
            WHERE uo.name ILIKE pat OR uo.subholdings::text ILIKE pat
        )
    ) u
),
stockbit_matches AS (
    SELECT
        scc.slug AS group_slug,
        COALESCE(cg.name, scc.catalog_name) AS group_name,
        scm.ticker,
        'stockbit_catalog' AS match_source
    FROM ownership_staging.stockbit_conglomerate_catalogs scc
    JOIN ownership_staging.stockbit_conglomerate_members scm ON scm.catalog_code = scc.catalog_code
    LEFT JOIN ownership_staging.conglomerate_groups cg ON cg.slug = scc.slug
),
combined AS (
    SELECT group_slug, group_name, ticker, match_source FROM manual_members
    UNION
    SELECT group_slug, group_name, ticker, match_source FROM ubo_matches
    UNION
    SELECT group_slug, group_name, ticker, match_source FROM stockbit_matches
)
SELECT 
    group_slug,
    group_name,
    ticker,
    string_agg(DISTINCT match_source, '+') AS source_detail
FROM combined
GROUP BY group_slug, group_name, ticker;

-- 12. Corporate Action Splits & Factor Adjustment
CREATE TABLE IF NOT EXISTS ownership_staging.corporate_action_splits (
    ticker varchar(16) NOT NULL,
    action_type varchar(32) NOT NULL,
    ex_date date NOT NULL,
    ratio_old numeric,
    ratio_new numeric,
    split_factor numeric NOT NULL,
    raw_payload jsonb,
    fetched_at timestamp with time zone DEFAULT now(),
    PRIMARY KEY (ticker, action_type, ex_date)
);

CREATE OR REPLACE FUNCTION ownership_staging.fn_split_adjustment_factor(p_ticker text, p_as_of_date date)
RETURNS numeric AS $fn$
DECLARE
    v_factor numeric := 1.0;
    r RECORD;
BEGIN
    FOR r IN 
        SELECT split_factor 
        FROM ownership_staging.corporate_action_splits
        WHERE ticker = p_ticker 
          AND ex_date > p_as_of_date
    LOOP
        v_factor := v_factor * r.split_factor;
    END LOOP;
    RETURN v_factor;
END;
$fn$ LANGUAGE plpgsql STABLE;

-- 13. KSEI Balancepos (Official Monthly Securities Ownership Breakdown)
CREATE TABLE IF NOT EXISTS ownership_staging.ksei_balancepos_periods (
    period_date DATE PRIMARY KEY,
    total_emitens INTEGER NOT NULL DEFAULT 0,
    source_url TEXT NOT NULL,
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE IF NOT EXISTS ownership_staging.ksei_balancepos_items (
    period_date DATE NOT NULL,
    ticker TEXT NOT NULL,
    sec_type TEXT NOT NULL DEFAULT 'EQUITY',
    sec_num NUMERIC(24, 0) NOT NULL,
    price NUMERIC(15, 2),
    local_is NUMERIC(24, 0) DEFAULT 0,
    local_cp NUMERIC(24, 0) DEFAULT 0,
    local_pf NUMERIC(24, 0) DEFAULT 0,
    local_ib NUMERIC(24, 0) DEFAULT 0,
    local_id NUMERIC(24, 0) DEFAULT 0,
    local_mf NUMERIC(24, 0) DEFAULT 0,
    local_sc NUMERIC(24, 0) DEFAULT 0,
    local_fd NUMERIC(24, 0) DEFAULT 0,
    local_ot NUMERIC(24, 0) DEFAULT 0,
    local_total NUMERIC(24, 0) NOT NULL,
    foreign_is NUMERIC(24, 0) DEFAULT 0,
    foreign_cp NUMERIC(24, 0) DEFAULT 0,
    foreign_pf NUMERIC(24, 0) DEFAULT 0,
    foreign_ib NUMERIC(24, 0) DEFAULT 0,
    foreign_id NUMERIC(24, 0) DEFAULT 0,
    foreign_mf NUMERIC(24, 0) DEFAULT 0,
    foreign_sc NUMERIC(24, 0) DEFAULT 0,
    foreign_fd NUMERIC(24, 0) DEFAULT 0,
    foreign_ot NUMERIC(24, 0) DEFAULT 0,
    foreign_total NUMERIC(24, 0) NOT NULL,
    total_scriptless NUMERIC(24, 0) NOT NULL,
    pct_scriptless NUMERIC(8, 4),
    pct_asing NUMERIC(8, 4),
    pct_ritel NUMERIC(8, 4),
    source TEXT NOT NULL DEFAULT 'ksei_balancepos',
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (period_date, ticker)
);
CREATE INDEX IF NOT EXISTS idx_ksei_bp_ticker ON ownership_staging.ksei_balancepos_items (ticker);
CREATE INDEX IF NOT EXISTS idx_ksei_bp_period ON ownership_staging.ksei_balancepos_items (period_date);

-- 14. KSEI Statis (Official Monthly Master Securities File)
CREATE TABLE IF NOT EXISTS ownership_staging.ksei_statis_items (
    period_date DATE NOT NULL,
    ticker TEXT NOT NULL,
    description TEXT,
    sec_type TEXT,
    isin_code TEXT,
    issuer_name TEXT,
    status TEXT,
    listing_date DATE,
    nominal_value NUMERIC(18, 2),
    num_of_sec NUMERIC(24, 0),
    total_scripless NUMERIC(24, 0),
    local_pct NUMERIC(8, 4),
    foreign_pct NUMERIC(8, 4),
    sector TEXT,
    closing_price NUMERIC(15, 2),
    source TEXT NOT NULL DEFAULT 'ksei_statis',
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (period_date, ticker)
);
CREATE INDEX IF NOT EXISTS idx_ksei_statis_ticker ON ownership_staging.ksei_statis_items (ticker);

-- 15. View: Normalized KSEI Composition (Local, Foreign, Retail, Institution)
DROP VIEW IF EXISTS ownership_staging.v_composition_ksei_normalized;
CREATE OR REPLACE VIEW ownership_staging.v_composition_ksei_normalized AS
WITH period_holder_date AS (
    SELECT
        kp.period_date,
        (
            SELECT MAX(hp.report_date)
            FROM (SELECT DISTINCT report_date FROM ownership_staging.holders) hp
            WHERE hp.report_date <= kp.period_date
        ) AS effective_holder_date
    FROM (SELECT DISTINCT period_date FROM ownership_staging.ksei_balancepos_items) kp
),
for_named AS (
    SELECT 
        k.ticker,
        k.period_date,
        SUM(h.pct) AS raw_for_total_pct,
        ROUND((SUM(h.scripless) * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS named_for_gt1_pct
    FROM ownership_staging.ksei_balancepos_items k
    JOIN period_holder_date phd ON phd.period_date = k.period_date
    JOIN ownership_staging.holders h 
      ON h.ticker = k.ticker AND h.report_date = phd.effective_holder_date
    WHERE 
        UPPER(TRIM(COALESCE(h.location, ''))) = 'A'
        OR (
            NULLIF(TRIM(h.location), '') IS NULL AND (
                (NULLIF(TRIM(h.nationality), '') IS NOT NULL AND UPPER(TRIM(h.nationality)) NOT IN ('INDONESIAN', 'INDONESIA', 'LOCAL'))
                OR (NULLIF(TRIM(h.domicile), '') IS NOT NULL AND UPPER(TRIM(h.domicile)) NOT IN ('INDONESIA', 'INDONESIAN', 'LOCAL'))
                OR h.classification ILIKE '%FOREIGN%'
            )
        )
    GROUP BY k.ticker, k.period_date, k.total_scriptless
),
ind_named AS (
    SELECT 
        k.ticker,
        k.period_date,
        SUM(h.pct) AS raw_ind_total_pct,
        ROUND((SUM(h.scripless) * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS named_ind_gt1_pct
    FROM ownership_staging.ksei_balancepos_items k
    JOIN period_holder_date phd ON phd.period_date = k.period_date
    JOIN ownership_staging.holders h 
      ON h.ticker = k.ticker AND h.report_date = phd.effective_holder_date
    WHERE 
        NOT (
            UPPER(TRIM(COALESCE(h.location, ''))) = 'A'
            OR (
                NULLIF(TRIM(h.location), '') IS NULL AND (
                    (NULLIF(TRIM(h.nationality), '') IS NOT NULL AND UPPER(TRIM(h.nationality)) NOT IN ('INDONESIAN', 'INDONESIA', 'LOCAL'))
                    OR (NULLIF(TRIM(h.domicile), '') IS NOT NULL AND UPPER(TRIM(h.domicile)) NOT IN ('INDONESIA', 'INDONESIAN', 'LOCAL'))
                    OR h.classification ILIKE '%FOREIGN%'
                )
            )
        )
        AND (
            h.classification IN ('Individual', 'Perorangan')
            OR h.investor_type = 'ID'
        )
    GROUP BY k.ticker, k.period_date, k.total_scriptless
)
SELECT
    k.period_date,
    k.ticker,
    k.sec_num AS total_shares,
    k.total_scriptless,
    k.pct_scriptless,
    k.pct_asing,
    CASE 
        WHEN COALESCE(fn.named_for_gt1_pct, 0.0) <= k.pct_asing + 0.01 
        THEN COALESCE(fn.named_for_gt1_pct, 0.0)
        ELSE k.pct_asing 
    END AS pct_asing_gt1,
    CASE 
        WHEN COALESCE(fn.named_for_gt1_pct, 0.0) <= k.pct_asing + 0.01 
        THEN ROUND(GREATEST(0.0, k.pct_asing - COALESCE(fn.named_for_gt1_pct, 0.0))::numeric, 4)
        ELSE 0.0 
    END AS pct_asing_lt1,
    k.pct_ritel AS pct_ritel_ksei_id,
    CASE 
        WHEN COALESCE(i.named_ind_gt1_pct, 0.0) <= k.pct_ritel + 0.01 
        THEN COALESCE(i.named_ind_gt1_pct, 0.0)
        ELSE k.pct_ritel 
    END AS pct_individual_gt1,
    CASE 
        WHEN COALESCE(i.named_ind_gt1_pct, 0.0) <= k.pct_ritel + 0.01 
        THEN ROUND(GREATEST(0.0, k.pct_ritel - COALESCE(i.named_ind_gt1_pct, 0.0))::numeric, 4)
        ELSE 0.0 
    END AS pct_ritel_pure,
    ROUND((k.local_cp * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_local_corporate,
    ROUND((k.local_is * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_local_insurance,
    ROUND((k.local_pf * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_local_pension,
    ROUND((k.local_mf * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_local_mutual_fund,
    ROUND((k.local_ib * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_local_bank,
    ROUND((k.local_sc * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_local_securities,
    ROUND((k.local_fd * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_local_foundation,
    ROUND((k.local_ot * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_local_other,
    ROUND(((k.local_total - k.local_id) * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_local_institution,
    ROUND((k.foreign_cp * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_foreign_corporate,
    ROUND((k.foreign_is * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_foreign_insurance,
    ROUND((k.foreign_pf * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_foreign_pension,
    ROUND((k.foreign_mf * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_foreign_mutual_fund,
    ROUND((k.foreign_ib * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_foreign_bank,
    ROUND((k.foreign_sc * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_foreign_securities,
    ROUND((k.foreign_fd * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_foreign_foundation,
    ROUND((k.foreign_ot * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_foreign_other,
    ROUND(((k.foreign_total - k.foreign_id) * 100.0 / NULLIF(k.total_scriptless, 0)), 4) AS pct_foreign_institution,
    COALESCE(fn.named_for_gt1_pct, 0.0) AS raw_foreign_gt1_pct,
    COALESCE(i.named_ind_gt1_pct, 0.0) AS raw_individual_gt1_pct,
    (
        COALESCE(fn.named_for_gt1_pct, 0.0) <= k.pct_asing + 0.01 
        AND COALESCE(i.named_ind_gt1_pct, 0.0) <= k.pct_ritel + 0.01
    ) AS is_valid
FROM ownership_staging.ksei_balancepos_items k
LEFT JOIN ind_named i 
  ON i.ticker = k.ticker AND i.period_date = k.period_date
LEFT JOIN for_named fn 
  ON fn.ticker = k.ticker AND fn.period_date = k.period_date;

-- 16. View: T5 Transactions (Compatible with Majorholder Movements)
CREATE OR REPLACE VIEW ownership_staging.v_t5_transactions AS
SELECT 
    ticker,
    movement_date,
    name AS investor_name,
    broker_code AS broker,
    action_type AS action,
    ROUND(change_shares / 100.0) AS change_lot,
    ROUND(value / 1000000000.0, 4) AS value_m,
    price,
    change_pct
FROM ownership_staging.majorholder_movements
WHERE broker_code IS NOT NULL AND broker_code != '';

-- 17. IDX BAE Monthly Shareholder Registration Reports (SID History)
CREATE TABLE IF NOT EXISTS ownership_staging.idx_shareholder_reports (
    period_date DATE NOT NULL,
    ticker VARCHAR(16) NOT NULL,
    total_shareholders INTEGER NOT NULL,
    prev_shareholders INTEGER,
    change_shareholders INTEGER,
    pct_shareholders_change NUMERIC(8, 4),
    bae_name VARCHAR(150),
    announcement_id VARCHAR(100),
    attachment_url TEXT,
    source TEXT NOT NULL DEFAULT 'idx_bae',
    batch_id UUID NOT NULL REFERENCES ownership_staging.ingest_runs (batch_id),
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (period_date, ticker)
);
CREATE INDEX IF NOT EXISTS idx_idx_sh_ticker ON ownership_staging.idx_shareholder_reports (ticker);
CREATE INDEX IF NOT EXISTS idx_idx_sh_period ON ownership_staging.idx_shareholder_reports (period_date);

-- 18. View: Monthly SID Growth & Retail Distribution
DROP VIEW IF EXISTS ownership_staging.v_sid_history;
CREATE OR REPLACE VIEW ownership_staging.v_sid_history AS
SELECT
    r.ticker,
    r.period_date,
    to_char(r.period_date, 'YYYY-MM') AS month_key,
    r.total_shareholders,
    r.prev_shareholders,
    r.change_shareholders,
    r.pct_shareholders_change,
    r.bae_name,
    k.pct_ritel AS ksei_pct_ritel,
    k.local_id AS ksei_local_id_shares,
    ROUND(k.local_id / NULLIF(r.total_shareholders, 0)) AS avg_retail_shares,
    r.attachment_url,
    r.fetched_at
FROM ownership_staging.idx_shareholder_reports r
LEFT JOIN ownership_staging.ksei_balancepos_items k
  ON k.ticker = r.ticker AND k.period_date = r.period_date;

-- 19. KSEI Overbooking & Crossing Settlement Metrics (K26-K31)
CREATE TABLE IF NOT EXISTS ownership_staging.ksei_overbooking_metrics (
    period_month      DATE NOT NULL,
    period_label      TEXT NOT NULL,
    metric_type       TEXT NOT NULL,
    fop_val           NUMERIC(24, 4) DEFAULT 0,
    vp_val            NUMERIC(24, 4) DEFAULT 0,
    total_val         NUMERIC(24, 4) DEFAULT 0,
    fop_ratio         NUMERIC(8, 4) DEFAULT 0,
    source            TEXT NOT NULL DEFAULT 'ksei_api',
    source_endpoint   TEXT NOT NULL,
    fetched_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
    ingested_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (period_month, metric_type)
);
CREATE INDEX IF NOT EXISTS idx_ksei_ob_month ON ownership_staging.ksei_overbooking_metrics (period_month);
CREATE INDEX IF NOT EXISTS idx_ksei_ob_metric ON ownership_staging.ksei_overbooking_metrics (metric_type);

-- 20. View: Monthly Aggregated KSEI Overbooking Metrics
DROP VIEW IF EXISTS ownership_staging.v_ksei_overbooking_monthly;
CREATE OR REPLACE VIEW ownership_staging.v_ksei_overbooking_monthly AS
SELECT 
    period_month,
    period_label,
    MAX(CASE WHEN metric_type = 'value' THEN total_val END) AS turnover_value_total,
    MAX(CASE WHEN metric_type = 'value' THEN fop_val END) AS turnover_value_fop,
    MAX(CASE WHEN metric_type = 'value' THEN vp_val END) AS turnover_value_vp,
    MAX(CASE WHEN metric_type = 'value' THEN fop_ratio END) AS value_fop_ratio,
    MAX(CASE WHEN metric_type = 'volume' THEN total_val END) AS volume_total,
    MAX(CASE WHEN metric_type = 'volume' THEN fop_val END) AS volume_fop,
    MAX(CASE WHEN metric_type = 'volume' THEN vp_val END) AS volume_vp,
    MAX(CASE WHEN metric_type = 'volume' THEN fop_ratio END) AS volume_fop_ratio,
    MAX(CASE WHEN metric_type = 'frequency' THEN total_val END) AS freq_total,
    MAX(CASE WHEN metric_type = 'frequency' THEN fop_val END) AS freq_fop,
    MAX(CASE WHEN metric_type = 'frequency' THEN vp_val END) AS freq_vp,
    MAX(CASE WHEN metric_type = 'cnf' THEN total_val END) AS cnf_total,
    MAX(CASE WHEN metric_type = 'cnf' THEN fop_val END) AS cnf_fop,
    MAX(CASE WHEN metric_type = 'sectrs' THEN total_val END) AS sectrs_total,
    MAX(CASE WHEN metric_type = 'sectrs' THEN fop_val END) AS sectrs_fop,
    MAX(CASE WHEN metric_type = 'bts' THEN total_val END) AS bts_total,
    MAX(CASE WHEN metric_type = 'bts' THEN fop_val END) AS bts_fop
FROM ownership_staging.ksei_overbooking_metrics
GROUP BY period_month, period_label
ORDER BY period_month DESC;

-- 21. IDX Company Profiles (I02 GetCompanyProfiles)
CREATE TABLE IF NOT EXISTS ownership_staging.idx_company_profiles (
    ticker VARCHAR(16) PRIMARY KEY,
    name TEXT NOT NULL,
    sector TEXT,
    sub_sector TEXT,
    industry TEXT,
    sub_industry TEXT,
    board TEXT,
    bae_name TEXT,
    website TEXT,
    email TEXT,
    phone TEXT,
    address TEXT,
    business_activity TEXT,
    listing_date DATE,
    logo_url TEXT,
    status TEXT DEFAULT 'ACTV',
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_idx_cp_sector ON ownership_staging.idx_company_profiles (sector);
CREATE INDEX IF NOT EXISTS idx_idx_cp_board ON ownership_staging.idx_company_profiles (board);

-- 22. IDX Official Controller & Major Shareholders (I03 GetCompanyProfilesDetail)
CREATE TABLE IF NOT EXISTS ownership_staging.idx_company_shareholders (
    ticker VARCHAR(16) NOT NULL,
    name TEXT NOT NULL,
    shares NUMERIC(24, 0) NOT NULL DEFAULT 0,
    percentage NUMERIC(8, 4) NOT NULL DEFAULT 0,
    is_controller BOOLEAN NOT NULL DEFAULT false,
    category TEXT,
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, name)
);
CREATE INDEX IF NOT EXISTS idx_idx_csh_ticker ON ownership_staging.idx_company_shareholders (ticker);
CREATE INDEX IF NOT EXISTS idx_idx_csh_ctrl ON ownership_staging.idx_company_shareholders (is_controller);

-- 23. IDX Official Dividend History (I03 GetCompanyProfilesDetail)
CREATE TABLE IF NOT EXISTS ownership_staging.idx_company_dividends (
    ticker VARCHAR(16) NOT NULL,
    fiscal_year VARCHAR(10) NOT NULL,
    dividend_type VARCHAR(20) NOT NULL,
    cash_dividend_per_share NUMERIC(15, 4) NOT NULL DEFAULT 0,
    currency VARCHAR(10) DEFAULT 'IDR',
    cum_date DATE NOT NULL,
    ex_date DATE,
    recording_date DATE,
    payment_date DATE,
    fetched_at TIMESTAMPTZ NOT NULL,
    ingested_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (ticker, fiscal_year, cum_date, dividend_type)
);
CREATE INDEX IF NOT EXISTS idx_idx_cdiv_ticker ON ownership_staging.idx_company_dividends (ticker);
CREATE INDEX IF NOT EXISTS idx_idx_cdiv_cum ON ownership_staging.idx_company_dividends (cum_date);

-- 24. View: Company Overview & Governance Snapshot
DROP VIEW IF EXISTS ownership_staging.v_idx_company_overview;
CREATE OR REPLACE VIEW ownership_staging.v_idx_company_overview AS
SELECT 
    cp.ticker,
    cp.name,
    cp.sector,
    cp.sub_sector,
    cp.board,
    cp.bae_name,
    cp.website,
    cp.listing_date,
    ctrl.controller_name,
    ctrl.controller_pct,
    div.last_cum_date,
    div.last_dividend_per_share,
    div.last_fiscal_year,
    cp.fetched_at
FROM ownership_staging.idx_company_profiles cp
LEFT JOIN LATERAL (
    SELECT 
        string_agg(name, ', ') AS controller_name,
        SUM(percentage) AS controller_pct
    FROM ownership_staging.idx_company_shareholders
    WHERE ticker = cp.ticker AND is_controller = true
) ctrl ON true
LEFT JOIN LATERAL (
    SELECT 
        cum_date AS last_cum_date,
        cash_dividend_per_share AS last_dividend_per_share,
        fiscal_year AS last_fiscal_year
    FROM ownership_staging.idx_company_dividends
    WHERE ticker = cp.ticker
    ORDER BY cum_date DESC
    LIMIT 1
) div ON true;

COMMIT;
