-- +goose Up
DROP TRIGGER vms_account ON vms;
DROP TRIGGER disks_account ON disks;
DROP TRIGGER images_account ON images;
DROP TRIGGER env_vars_account ON env_vars;
DROP TRIGGER integrations_account ON integrations;
DROP TRIGGER dashboards_account ON dashboards;
DROP TRIGGER networks_account ON networks;
DROP TRIGGER nodes_account ON nodes;
DROP TRIGGER telemetry_tokens_account ON telemetry_tokens;
DROP FUNCTION resource_account();
DROP TRIGGER teams_account ON teams;
DROP FUNCTION teams_account();
DROP FUNCTION account_for(uuid, uuid, boolean);
DROP FUNCTION account_name(uuid, text, uuid);

ALTER TABLE accounts DROP COLUMN team_id;
ALTER TABLE vms DROP COLUMN user_id, DROP COLUMN team_id;
ALTER TABLE disks DROP COLUMN user_id, DROP COLUMN team_id;
ALTER TABLE images DROP COLUMN scope, DROP COLUMN team_id, DROP COLUMN user_id;
ALTER TABLE env_vars DROP COLUMN scope, DROP COLUMN team_id, DROP COLUMN user_id;
ALTER TABLE integrations DROP COLUMN scope, DROP COLUMN team_id, DROP COLUMN user_id;
ALTER TABLE dashboards DROP COLUMN scope, DROP COLUMN team_id, DROP COLUMN user_id;
ALTER TABLE image_defaults DROP COLUMN scope, DROP COLUMN team_id, DROP COLUMN user_id;
ALTER TABLE vm_history DROP COLUMN user_id, DROP COLUMN team_id;
DROP TABLE role_bindings, role_rules, team_members, teams;

-- A migrated team limit gives way to a limit set on its account since; user limits have no account.
DELETE FROM limits l USING limits a WHERE l.account_id = a.account_id AND l.scope NOT LIKE 'account:%' AND a.scope LIKE 'account:%';
DELETE FROM limits WHERE account_id IS NULL AND scope <> 'org';
ALTER TABLE limits DROP CONSTRAINT limits_pkey, DROP COLUMN scope;
CREATE UNIQUE INDEX limits_org ON limits (org_id) WHERE account_id IS NULL;
CREATE UNIQUE INDEX limits_account ON limits (account_id);

-- Disks, telemetry tokens and VM history outlive a deleted account, so their account stays nullable.
ALTER TABLE vms ALTER COLUMN account_id SET NOT NULL;
ALTER TABLE images ALTER COLUMN account_id SET NOT NULL;
ALTER TABLE env_vars ALTER COLUMN account_id SET NOT NULL;
ALTER TABLE integrations ALTER COLUMN account_id SET NOT NULL;
ALTER TABLE dashboards ALTER COLUMN account_id SET NOT NULL;
ALTER TABLE networks ALTER COLUMN account_id SET NOT NULL;
ALTER TABLE nodes ALTER COLUMN account_id SET NOT NULL;
ALTER TABLE image_defaults ALTER COLUMN account_id SET NOT NULL;

ALTER TABLE vms DROP CONSTRAINT vms_org_id_name_key;
CREATE UNIQUE INDEX vms_account_name ON vms (account_id, name);
DROP INDEX disks_live_name;
CREATE UNIQUE INDEX disks_live_name ON disks (account_id, name) WHERE deleted_at IS NULL;
ALTER TABLE networks DROP CONSTRAINT networks_org_id_name_key;
CREATE UNIQUE INDEX networks_account_name ON networks (account_id, name);
ALTER TABLE nodes DROP CONSTRAINT nodes_org_id_name_key;
CREATE UNIQUE INDEX nodes_account_name ON nodes (account_id, name);

-- +goose Down
DO $$ BEGIN RAISE EXCEPTION '00039 dropped the old permission model and cannot be undone; restore the pre-upgrade backup'; END $$;
