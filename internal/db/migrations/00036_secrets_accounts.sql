-- +goose Up
DROP INDEX env_vars_unique;
CREATE UNIQUE INDEX env_vars_account_name ON env_vars (account_id, name);
DROP INDEX integrations_unique;

-- +goose Down
DROP INDEX env_vars_account_name;
CREATE UNIQUE INDEX env_vars_unique ON env_vars (org_id, scope, coalesce(team_id, user_id, '00000000-0000-0000-0000-000000000000'::uuid), name);
CREATE UNIQUE INDEX integrations_unique ON integrations (org_id, scope, coalesce(team_id, user_id, '00000000-0000-0000-0000-000000000000'::uuid), kind);
