-- P0: percepat SELECT DISTINCT broker_code (/api/broker-flow/whales) dari seq scan 2.8M baris.
CREATE INDEX IF NOT EXISTS idx_broker_activity_broker_code ON public.broker_activity(broker_code);
