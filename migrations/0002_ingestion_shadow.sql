-- 0002_ingestion_shadow.sql
-- Aditif & backward-compatible (Tahap 2): schema bayangan untuk dual-run.
-- Tidak menyentuh tabel produksi, tidak mengubah kolom/PK yang sudah ada.
-- Produksi tetap membaca jalur lama sampai gerbang parity Tahap 2 lulus.

BEGIN;

CREATE SCHEMA IF NOT EXISTS ingestion_shadow;

-- Salinan struktur broker_activity (kolom sesuai produksi + provenance).
CREATE TABLE IF NOT EXISTS ingestion_shadow.broker_activity (
    date              DATE        NOT NULL,
    ticker            VARCHAR     NOT NULL,
    broker_code       VARCHAR     NOT NULL,
    participant_type  VARCHAR,
    buy_value         NUMERIC,
    sell_value        NUMERIC,
    net_value         NUMERIC,
    buy_lot           NUMERIC,
    sell_lot          NUMERIC,
    frequency         INTEGER,
    buy_avg_price     NUMERIC,
    sell_avg_price    NUMERIC,
    fetched_at        TIMESTAMPTZ,
    source            VARCHAR(16),
    source_fetched_at TIMESTAMPTZ,
    shadow_written_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (date, ticker, broker_code)
);
CREATE INDEX IF NOT EXISTS shadow_ba_source_date_idx
    ON ingestion_shadow.broker_activity (source, date);

-- Salinan struktur broker_flow + provenance + kolom turunan CTS.
CREATE TABLE IF NOT EXISTS ingestion_shadow.broker_flow (
    date              DATE        NOT NULL,
    ticker            VARCHAR     NOT NULL,
    bandar_signal     VARCHAR,
    bandar_signal_score SMALLINT,
    foreign_net_broker NUMERIC,
    local_net_broker   NUMERIC,
    gov_net_broker     NUMERIC,
    foreign_net_flow   NUMERIC,
    domestic_net_flow  NUMERIC,
    total_value        NUMERIC,
    foreign_signal     VARCHAR,
    conclusion_broker  TEXT,
    conclusion_flow    TEXT,
    fetched_at         TIMESTAMPTZ,
    source             VARCHAR(16),
    source_fetched_at  TIMESTAMPTZ,
    shadow_written_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (date, ticker)
);
CREATE INDEX IF NOT EXISTS shadow_bf_source_date_idx
    ON ingestion_shadow.broker_flow (source, date);

-- Salinan struktur prices (IDX) untuk dual-run.
CREATE TABLE IF NOT EXISTS ingestion_shadow.prices (
    date              DATE    NOT NULL,
    ticker            VARCHAR NOT NULL,
    open              NUMERIC,
    high              NUMERIC,
    low               NUMERIC,
    close             NUMERIC,
    volume            BIGINT,
    foreign_buy       BIGINT,
    foreign_sell      BIGINT,
    value             BIGINT,
    frequency         INTEGER,
    non_regular_volume BIGINT,
    non_regular_value  BIGINT,
    source            VARCHAR(16),
    source_fetched_at TIMESTAMPTZ,
    shadow_written_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (date, ticker)
);
CREATE INDEX IF NOT EXISTS shadow_prices_source_date_idx
    ON ingestion_shadow.prices (source, date);

-- Salinan ringkas idx_broker_summary / idx_index_summary.
CREATE TABLE IF NOT EXISTS ingestion_shadow.idx_broker_summary (
    date       DATE    NOT NULL,
    id_firm    VARCHAR NOT NULL,
    firm_name  VARCHAR,
    volume     BIGINT,
    value      BIGINT,
    frequency  INTEGER,
    source     VARCHAR(16),
    fetched_at TIMESTAMPTZ,
    PRIMARY KEY (date, id_firm)
);

CREATE TABLE IF NOT EXISTS ingestion_shadow.idx_index_summary (
    date       DATE    NOT NULL,
    index_code VARCHAR NOT NULL,
    index_name VARCHAR,
    close      NUMERIC,
    volume     BIGINT,
    value      BIGINT,
    market_cap NUMERIC,
    source     VARCHAR(16),
    fetched_at TIMESTAMPTZ,
    PRIMARY KEY (date, index_code)
);

COMMIT;
