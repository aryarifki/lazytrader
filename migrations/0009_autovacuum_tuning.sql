-- P1: autovacuum lebih agresif untuk tabel besar (ambang 20% -> 5%).
ALTER TABLE public.broker_activity SET (autovacuum_vacuum_scale_factor = 0.05);
-- ml_pit.prices_adjusted milik role postgres; jalankan baris ini sebagai postgres.
ALTER TABLE ml_pit.prices_adjusted SET (autovacuum_vacuum_scale_factor = 0.05);
