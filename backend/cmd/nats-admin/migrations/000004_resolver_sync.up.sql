ALTER TABLE tenants
  ADD COLUMN resolver_synced BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN resolver_error  TEXT,
  ADD COLUMN synced_at       TIMESTAMPTZ;
