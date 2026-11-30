-- +goose Up
CREATE TABLE account_bindings (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    account_id uuid NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    user_id uuid NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    builtin text CHECK (builtin IN ('viewer', 'member', 'admin')),
    role_id uuid REFERENCES roles (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((builtin IS NULL) <> (role_id IS NULL)),
    UNIQUE NULLS NOT DISTINCT (account_id, user_id, builtin, role_id)
);
CREATE INDEX account_bindings_user ON account_bindings (user_id);

CREATE TABLE policy_rules (
    role_id uuid NOT NULL REFERENCES roles (id) ON DELETE CASCADE,
    position int NOT NULL,
    effect text NOT NULL CHECK (effect IN ('allow', 'deny')),
    actions text[] NOT NULL,
    resources text[] NOT NULL,
    conditions jsonb NOT NULL DEFAULT '[]',
    PRIMARY KEY (role_id, position)
);

CREATE TABLE account_shares (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_account_id uuid NOT NULL REFERENCES accounts (id) ON DELETE CASCADE,
    grantees uuid[] NOT NULL,
    effect text NOT NULL CHECK (effect IN ('allow', 'deny')),
    actions text[] NOT NULL,
    resources text[] NOT NULL,
    conditions jsonb NOT NULL DEFAULT '[]',
    created_by uuid REFERENCES users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX account_shares_grantees ON account_shares USING gin (grantees);

CREATE TABLE accounts_migration (
    done boolean PRIMARY KEY DEFAULT true,
    report jsonb NOT NULL,
    at timestamptz NOT NULL DEFAULT now(),
    CHECK (done)
);

ALTER TABLE role_parents DROP CONSTRAINT role_parents_parent_builtin_check;
ALTER TABLE role_parents ADD CONSTRAINT role_parents_parent_builtin_check CHECK (parent_builtin IN ('viewer', 'member', 'admin'));
ALTER TABLE limits ADD COLUMN account_id uuid REFERENCES accounts (id) ON DELETE CASCADE;
ALTER TABLE invites ADD COLUMN bindings jsonb NOT NULL DEFAULT '[]';
ALTER TABLE vm_history ADD COLUMN account_id uuid REFERENCES accounts (id) ON DELETE SET NULL;
ALTER TABLE image_defaults ADD COLUMN account_id uuid REFERENCES accounts (id) ON DELETE CASCADE;

-- +goose Down
ALTER TABLE image_defaults DROP COLUMN account_id;
ALTER TABLE vm_history DROP COLUMN account_id;
ALTER TABLE invites DROP COLUMN bindings;
ALTER TABLE limits DROP COLUMN account_id;
DELETE FROM role_parents WHERE parent_builtin = 'viewer';
ALTER TABLE role_parents DROP CONSTRAINT role_parents_parent_builtin_check;
ALTER TABLE role_parents ADD CONSTRAINT role_parents_parent_builtin_check CHECK (parent_builtin IN ('member', 'admin'));
DROP TABLE accounts_migration;
DROP TABLE account_shares;
DROP TABLE policy_rules;
DROP TABLE account_bindings;
