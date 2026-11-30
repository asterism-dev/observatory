-- +goose Up
ALTER TABLE vms DROP CONSTRAINT vms_check;
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION resource_account() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    j jsonb := to_jsonb(NEW);
    o jsonb := CASE WHEN TG_OP = 'UPDATE' THEN to_jsonb(OLD) END;
    derive boolean;
BEGIN
    derive := NEW.account_id IS NULL
        OR (TG_OP = 'UPDATE'
            AND NEW.account_id IS NOT DISTINCT FROM (o->>'account_id')::uuid
            AND ROW(j->'org_id', j->'team_id', j->'platform') IS DISTINCT FROM ROW(o->'org_id', o->'team_id', o->'platform'));
    IF derive THEN
        NEW.account_id := account_for((j->>'org_id')::uuid, (j->>'team_id')::uuid, coalesce((j->>'platform')::boolean, false));
    END IF;
    IF NEW.created_by IS NULL AND j->>'user_id' IS NOT NULL THEN
        NEW.created_by := (j->>'user_id')::uuid;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
ALTER TABLE disks DROP CONSTRAINT disks_check;
UPDATE vm_history SET account_id = account_for(org_id, team_id, false) WHERE account_id IS NULL;

-- +goose Down
ALTER TABLE disks ADD CONSTRAINT disks_check CHECK (deleted_at IS NOT NULL OR (user_id IS NULL) <> (team_id IS NULL)) NOT VALID;
ALTER TABLE vms ADD CONSTRAINT vms_check CHECK ((user_id IS NULL) <> (team_id IS NULL)) NOT VALID;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION resource_account() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    j jsonb := to_jsonb(NEW);
BEGIN
    NEW.account_id := account_for((j->>'org_id')::uuid, (j->>'team_id')::uuid, coalesce((j->>'platform')::boolean, false));
    IF NEW.created_by IS NULL AND j->>'user_id' IS NOT NULL THEN
        NEW.created_by := (j->>'user_id')::uuid;
    END IF;
    RETURN NEW;
END
$$;
-- +goose StatementEnd
