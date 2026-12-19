-- 0006_ml_ops.sql
-- Model registry + frozen forward study for LazyTrader's ML pipeline.
-- Own schema so SMtracker's public.ml_model_registry keeps running untouched.
-- Additive only; safe to re-run.
BEGIN;

CREATE SCHEMA IF NOT EXISTS ml_ops;

-- One row per trained model version. Promotion is decided by gate_status, never by hand.
CREATE TABLE IF NOT EXISTS ml_ops.model_registry (
    version         VARCHAR(64)  PRIMARY KEY,
    created_at      TIMESTAMPTZ  NOT NULL DEFAULT now(),
    feature_version VARCHAR(20)  NOT NULL,
    dataset_hash    VARCHAR(64)  NOT NULL,          -- sha256 of the training frame (sorted, canonical)
    dataset_rows    INTEGER      NOT NULL,
    dataset_dates   INTEGER      NOT NULL,          -- unique signal dates, exposes sample scarcity
    train_start     DATE,
    train_end       DATE,
    n_folds         INTEGER,
    per_fold        JSONB,                          -- [{fold, n_train, n_test, roc_auc, brier, ...}]
    metrics         JSONB        NOT NULL,          -- mean/std/min/max + economic stats
    gate_status     VARCHAR(8)   NOT NULL CHECK (gate_status IN ('PASS','FAIL')),
    gate_reasons    JSONB,
    is_active       BOOLEAN      NOT NULL DEFAULT FALSE,
    artifact_path   TEXT,
    notes           TEXT
);

-- At most one active model. Promotion must explicitly demote the previous one.
CREATE UNIQUE INDEX IF NOT EXISTS ml_ops_one_active_model
    ON ml_ops.model_registry ((is_active)) WHERE is_active;

-- Frozen forward study: predictions written before the outcome exists.
-- Rows are never updated in place; a resolved outcome lands in its own column
-- only after t1_date has passed, and resolved_at proves when we learned it.
CREATE TABLE IF NOT EXISTS ml_ops.forward_predictions (
    version        VARCHAR(64) NOT NULL REFERENCES ml_ops.model_registry(version),
    ticker         VARCHAR(10) NOT NULL,
    as_of_date     DATE        NOT NULL,
    prob_win       NUMERIC(8,6) NOT NULL,
    threshold      NUMERIC(8,6),
    would_trade    BOOLEAN,
    features_hash  VARCHAR(64),                     -- sha256 of the feature vector used
    logged_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- outcome, filled only after the label matured
    label_barrier  SMALLINT,
    touch_type     VARCHAR(20),
    t1_date        DATE,
    realized_return NUMERIC(12,6),
    resolved_at    TIMESTAMPTZ,
    PRIMARY KEY (version, ticker, as_of_date)
);
CREATE INDEX IF NOT EXISTS ml_ops_forward_unresolved
    ON ml_ops.forward_predictions (version, as_of_date) WHERE resolved_at IS NULL;

-- Drift monitoring: one row per feature per run, PSI vs the training reference.
CREATE TABLE IF NOT EXISTS ml_ops.feature_drift (
    version      VARCHAR(64) NOT NULL REFERENCES ml_ops.model_registry(version),
    checked_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    as_of_date   DATE        NOT NULL,
    feature      VARCHAR(64) NOT NULL,
    psi          NUMERIC(10,6),
    missing_rate NUMERIC(8,6),
    alert        BOOLEAN     NOT NULL DEFAULT FALSE,
    PRIMARY KEY (version, as_of_date, feature)
);

COMMIT;
