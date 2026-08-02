-- 003_drop_unused_tables.sql
-- Drops tables for unused subsystems after simplifying auth to env-configured single admin.
-- audit_logs CASCADE drops its trigger function too. The remaining tables
-- (tenants, tenant_keys, user_credentials) are required by credential
-- issuance/revocation and stay.

DROP TABLE IF EXISTS api_keys;
DROP TABLE IF EXISTS audit_logs CASCADE;
DROP TABLE IF EXISTS admin_users;
