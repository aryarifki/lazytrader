-- ====================================================================
-- Migration: 006_ml_monitoring_logs.sql
-- Description: ML Feature Monitoring and Drift Logs Table
-- Resolves Blueprint POIN 5: Continuous monitoring, PSI drift, and rolling expectancy
-- ====================================================================

CREATE TABLE IF NOT EXISTS public.ml_feature_monitoring_logs (
    log_id SERIAL PRIMARY KEY,
    monitored_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP,
    as_of_date DATE NOT NULL,
    total_signals INTEGER NOT NULL,
    recent_signals INTEGER NOT NULL,
    null_rate_violations JSONB DEFAULT '[]'::jsonb,
    psi_drift_violations JSONB DEFAULT '[]'::jsonb,
    model_age_days INTEGER,
    rolling_expectancy_20 NUMERIC(8,6),
    alert_triggered BOOLEAN DEFAULT FALSE,
    summary TEXT,
    created_at TIMESTAMP WITH TIME ZONE DEFAULT CURRENT_TIMESTAMP
);

CREATE INDEX IF NOT EXISTS idx_ml_feat_mon_date ON public.ml_feature_monitoring_logs (as_of_date);
