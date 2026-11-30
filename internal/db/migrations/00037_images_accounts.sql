-- +goose Up
DROP INDEX images_name_unique;
CREATE UNIQUE INDEX images_account_name ON images (account_id, name);
DROP INDEX image_defaults_unique;
UPDATE image_defaults SET scope = 'org', team_id = NULL, user_id = NULL WHERE account_id IS NOT NULL;
DELETE FROM image_defaults WHERE account_id IS NULL;
CREATE UNIQUE INDEX image_defaults_account ON image_defaults (account_id);

-- +goose Down
DROP INDEX image_defaults_account;
CREATE UNIQUE INDEX image_defaults_unique ON image_defaults (org_id, scope, coalesce(team_id, user_id, '00000000-0000-0000-0000-000000000000'::uuid));
DROP INDEX images_account_name;
CREATE UNIQUE INDEX images_name_unique ON images (org_id, scope, coalesce(team_id, user_id, '00000000-0000-0000-0000-000000000000'::uuid), name);
