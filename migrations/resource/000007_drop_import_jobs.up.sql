-- Drop the async import-job machinery: imports are now synchronous
-- single-transaction requests (idempotency is client-key driven), so the
-- import_jobs table and its worker/reclaim lifecycle are gone.
DROP TABLE IF EXISTS import_jobs;
