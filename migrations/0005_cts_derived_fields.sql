-- ADENDUM Tahap 5: kolom turunan untuk baris CTS (source='cts').
-- participant_type diturunkan dari public.broker_taxonomy.
-- buy_value/sell_value/buy_avg_price/sell_avg_price untuk CTS adalah TAKSIRAN
-- (lot x 100 x harga penutupan) dan wajib terbedakan dari nilai Stockbit asli.
BEGIN;

ALTER TABLE public.broker_activity
    ADD COLUMN IF NOT EXISTS value_source VARCHAR(24),
    ADD COLUMN IF NOT EXISTS participant_source VARCHAR(24),
    ADD COLUMN IF NOT EXISTS broker_category VARCHAR(24);

COMMENT ON COLUMN public.broker_activity.value_source IS
    'Asal nilai rupiah/avg: stockbit (asli) | cts_estimate (lot*100*close hari itu) | cts_estimate_fallback (close ct_baseline.ohlc_latest)';
COMMENT ON COLUMN public.broker_activity.participant_source IS
    'Asal participant_type: stockbit (asli) | taxonomy (public.broker_taxonomy) | unmapped (tidak ada di taxonomy)';
COMMENT ON COLUMN public.broker_activity.broker_category IS
    'Sub-tipe broker dari public.broker_taxonomy.category (institusi/retail/semi_ritel/semi_institusi)';

CREATE INDEX IF NOT EXISTS broker_activity_value_source_idx
    ON public.broker_activity (value_source) WHERE source = 'cts';

COMMIT;
