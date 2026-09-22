ALTER TABLE tenants
  DROP COLUMN resolver_synced,
  DROP COLUMN resolver_error,
  DROP COLUMN synced_at;
