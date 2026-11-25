-- +goose Up
DROP INDEX telemetry_tokens_active_name;
CREATE UNIQUE INDEX telemetry_tokens_active_name ON telemetry_tokens (account_id, name) WHERE revoked_at IS NULL;

-- +goose Down
DROP INDEX telemetry_tokens_active_name;
CREATE UNIQUE INDEX telemetry_tokens_active_name ON telemetry_tokens (org_id, name) WHERE revoked_at IS NULL;
