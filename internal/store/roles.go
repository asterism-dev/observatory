package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/asterism-dev/observatory/internal/authz"
	"github.com/asterism-dev/observatory/internal/policy"
)

// PolicySnapshot reads the whole policy; inside a transaction it sees that transaction's uncommitted rows.
func (s *Store) PolicySnapshot(ctx context.Context) (authz.Policy, error) {
	pool, ok := s.q.(*pgxpool.Pool)
	if !ok {
		return readPolicy(ctx, s.q)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return authz.Policy{}, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return readPolicy(ctx, tx)
}

func readPolicy(ctx context.Context, q querier) (authz.Policy, error) {
	var p authz.Policy
	rows, err := q.Query(ctx, `SELECT org_id, user_id, role FROM memberships`)
	if err != nil {
		return p, err
	}
	p.Memberships, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (m authz.MemberRole, err error) {
		err = r.Scan(&m.OrgID, &m.UserID, &m.Role)
		return
	})
	if err != nil {
		return p, err
	}

	rows, err = q.Query(ctx, `SELECT t.org_id, tm.team_id, tm.user_id, tm.admin FROM team_members tm JOIN teams t ON t.id = tm.team_id`)
	if err != nil {
		return p, err
	}
	p.TeamMembers, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (m authz.TeamMember, err error) {
		err = r.Scan(&m.OrgID, &m.TeamID, &m.UserID, &m.Admin)
		return
	})
	if err != nil {
		return p, err
	}

	rows, err = q.Query(ctx, `SELECT org_id, id FROM teams`)
	if err != nil {
		return p, err
	}
	p.Teams, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (t authz.TeamRef, err error) {
		err = r.Scan(&t.OrgID, &t.ID)
		return
	})
	if err != nil {
		return p, err
	}

	rows, err = q.Query(ctx, `SELECT org_id, id, user_id, team_id FROM vms`)
	if err != nil {
		return p, err
	}
	p.VMs, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (v authz.VMRef, err error) {
		err = r.Scan(&v.OrgID, &v.ID, &v.UserID, &v.TeamID)
		return
	})
	if err != nil {
		return p, err
	}

	rows, err = q.Query(ctx, `SELECT org_id, id, user_id, team_id FROM disks WHERE deleted_at IS NULL`)
	if err != nil {
		return p, err
	}
	p.Disks, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (d authz.DiskRef, err error) {
		err = r.Scan(&d.OrgID, &d.ID, &d.UserID, &d.TeamID)
		return
	})
	if err != nil {
		return p, err
	}

	if p.Roles, err = readRoles(ctx, q, nil); err != nil {
		return p, err
	}

	rows, err = q.Query(ctx, `SELECT org_id, subject, role_id FROM role_bindings`)
	if err != nil {
		return p, err
	}
	p.Bindings, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (b authz.Binding, err error) {
		err = r.Scan(&b.OrgID, &b.Subject, &b.RoleID)
		return
	})
	return p, err
}

// readRoles reads the custom roles of org, or of all orgs if org is nil, ordered by name.
func readRoles(ctx context.Context, q querier, org *uuid.UUID) ([]authz.CustomRole, error) {
	rows, err := q.Query(ctx, `SELECT id, org_id, name, description FROM roles WHERE $1::uuid IS NULL OR org_id = $1 ORDER BY name, id`, org)
	if err != nil {
		return nil, err
	}
	roles, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c authz.CustomRole, err error) {
		err = r.Scan(&c.ID, &c.OrgID, &c.Name, &c.Description)
		return
	})
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]*authz.CustomRole, len(roles))
	for i := range roles {
		byID[roles[i].ID] = &roles[i]
	}

	rows, err = q.Query(ctx, `SELECT role_id, effect, object, action FROM role_rules WHERE role_id IN (SELECT id FROM roles WHERE $1::uuid IS NULL OR org_id = $1) ORDER BY role_id, position`, org)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var r authz.Rule
		if err := rows.Scan(&id, &r.Effect, &r.Object, &r.Action); err != nil {
			return nil, err
		}
		if c := byID[id]; c != nil {
			c.Rules = append(c.Rules, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = q.Query(ctx, `SELECT role_id, coalesce(parent_builtin, parent_role::text) FROM role_parents WHERE parent_builtin IS DISTINCT FROM 'viewer' AND role_id IN (SELECT id FROM roles WHERE $1::uuid IS NULL OR org_id = $1) ORDER BY role_id, 2`, org)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id uuid.UUID
		var parent string
		if err := rows.Scan(&id, &parent); err != nil {
			return nil, err
		}
		if c := byID[id]; c != nil {
			c.Parents = append(c.Parents, parent)
		}
	}
	return roles, rows.Err()
}

var ErrInvalidParent = errors.New("invalid parent role")

// maxRoleDepth bounds the longest chain of custom roles through their parents.
const maxRoleDepth = 8

// LockOrg serializes IAM changes in an org, so concurrent writes can't combine into a cycle or an over-deep chain; take it first.
func (s *Store) LockOrg(ctx context.Context, orgID uuid.UUID) error {
	var one int
	err := s.q.QueryRow(ctx, "SELECT 1 FROM orgs WHERE id = $1 FOR UPDATE", orgID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

// readPolicyRoles reads the account-model custom roles of org, or of all orgs if org is nil, ordered by name.
func readPolicyRoles(ctx context.Context, q querier, org *uuid.UUID) ([]PolicyRole, error) {
	rows, err := q.Query(ctx, `SELECT id, org_id, name, description FROM roles WHERE $1::uuid IS NULL OR org_id = $1 ORDER BY name, id`, org)
	if err != nil {
		return nil, err
	}
	roles, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (p PolicyRole, err error) {
		err = r.Scan(&p.ID, &p.OrgID, &p.Name, &p.Description)
		return
	})
	if err != nil {
		return nil, err
	}
	byID := make(map[uuid.UUID]*PolicyRole, len(roles))
	for i := range roles {
		byID[roles[i].ID] = &roles[i]
	}

	rows, err = q.Query(ctx, `SELECT role_id, effect, actions, resources, conditions FROM policy_rules
		WHERE role_id IN (SELECT id FROM roles WHERE $1::uuid IS NULL OR org_id = $1) ORDER BY role_id, position`, org)
	if err != nil {
		return nil, err
	}
	var id uuid.UUID
	var rule policy.Rule
	var cond []byte
	if _, err := pgx.ForEachRow(rows, []any{&id, &rule.Effect, &rule.Actions, &rule.Resources, &cond}, func() error {
		r := rule
		r.Conditions = nil
		if err := json.Unmarshal(cond, &r.Conditions); err != nil {
			return err
		}
		if p := byID[id]; p != nil {
			p.Rules = append(p.Rules, r)
		}
		return nil
	}); err != nil {
		return nil, err
	}

	rows, err = q.Query(ctx, `SELECT role_id, coalesce(parent_builtin, parent_role::text) FROM role_parents
		WHERE role_id IN (SELECT id FROM roles WHERE $1::uuid IS NULL OR org_id = $1) ORDER BY role_id, 2`, org)
	if err != nil {
		return nil, err
	}
	var parent string
	if _, err := pgx.ForEachRow(rows, []any{&id, &parent}, func() error {
		if p := byID[id]; p != nil {
			p.Parents = append(p.Parents, parent)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return roles, nil
}

func (s *Store) Roles(ctx context.Context, org uuid.UUID) ([]PolicyRole, error) {
	return readPolicyRoles(ctx, s.q, &org)
}

func (s *Store) CreateRole(ctx context.Context, r PolicyRole) (PolicyRole, error) {
	err := s.InTx(ctx, func(tx *Store) error {
		if err := tx.LockOrg(ctx, r.OrgID); err != nil {
			return err
		}
		err := tx.q.QueryRow(ctx, "INSERT INTO roles (org_id, name, description) VALUES ($1, $2, $3) RETURNING id", r.OrgID, r.Name, r.Description).Scan(&r.ID)
		if isUniqueViolation(err) {
			return ErrConflict
		} else if err != nil {
			return err
		}
		return tx.writeRoleBody(ctx, r)
	})
	if err != nil {
		return PolicyRole{}, err
	}
	return r, nil
}

// UpdateRole replaces name, description, rules and parents of r.ID.
func (s *Store) UpdateRole(ctx context.Context, r PolicyRole) error {
	return s.InTx(ctx, func(tx *Store) error {
		if err := tx.LockOrg(ctx, r.OrgID); err != nil {
			return err
		}
		tag, err := tx.q.Exec(ctx, "UPDATE roles SET name = $3, description = $4 WHERE org_id = $1 AND id = $2", r.OrgID, r.ID, r.Name, r.Description)
		switch {
		case isUniqueViolation(err):
			return ErrConflict
		case err != nil:
			return err
		case tag.RowsAffected() == 0:
			return ErrNotFound
		}
		if _, err := tx.q.Exec(ctx, "DELETE FROM policy_rules WHERE role_id = $1", r.ID); err != nil {
			return err
		}
		if _, err := tx.q.Exec(ctx, "DELETE FROM role_parents WHERE role_id = $1", r.ID); err != nil {
			return err
		}
		return tx.writeRoleBody(ctx, r)
	})
}

// writeRoleBody inserts r's rules and parents; a parent that is r or descends from r is a cycle (ErrConflict).
func (s *Store) writeRoleBody(ctx context.Context, r PolicyRole) error {
	for i, rule := range r.Rules {
		cond, err := conditionsJSON(rule.Conditions)
		if err != nil {
			return err
		}
		if _, err := s.q.Exec(ctx, "INSERT INTO policy_rules (role_id, position, effect, actions, resources, conditions) VALUES ($1, $2, $3, $4, $5, $6)",
			r.ID, i, rule.Effect, rule.Actions, rule.Resources, cond); err != nil {
			return err
		}
	}
	var custom []uuid.UUID
	for _, parent := range r.Parents {
		var err error
		if policy.BuiltinRole(parent) != nil {
			_, err = s.q.Exec(ctx, "INSERT INTO role_parents (role_id, parent_builtin) VALUES ($1, $2)", r.ID, parent)
		} else {
			id, perr := uuid.Parse(parent)
			if perr != nil || id.String() != parent {
				return ErrInvalidParent
			}
			var tag pgconn.CommandTag
			tag, err = s.q.Exec(ctx, `INSERT INTO role_parents (role_id, parent_role)
				SELECT $1, id FROM roles WHERE org_id = $2 AND id = $3`, r.ID, r.OrgID, id)
			if err == nil && tag.RowsAffected() == 0 {
				return ErrInvalidParent
			}
			custom = append(custom, id)
		}
		if isUniqueViolation(err) {
			return ErrConflict
		} else if err != nil {
			return err
		}
	}
	var cycle bool
	err := s.q.QueryRow(ctx, `
		WITH RECURSIVE ancestors(id) AS (
			SELECT unnest($1::uuid[])
			UNION SELECT rp.parent_role FROM role_parents rp JOIN ancestors a ON rp.role_id = a.id WHERE rp.parent_role IS NOT NULL)
		SELECT EXISTS (SELECT 1 FROM ancestors WHERE id = $2)`, custom, r.ID).Scan(&cycle)
	if err != nil {
		return err
	}
	if cycle {
		return ErrConflict
	}
	var depth int
	if err := s.q.QueryRow(ctx, `
		WITH RECURSIVE chain(id, depth) AS (
			SELECT id, 1 FROM roles WHERE org_id = $1
			UNION ALL SELECT rp.parent_role, c.depth + 1 FROM chain c JOIN role_parents rp ON rp.role_id = c.id
			WHERE rp.parent_role IS NOT NULL AND c.depth <= $2)
		SELECT max(depth) FROM chain`, r.OrgID, maxRoleDepth).Scan(&depth); err != nil {
		return err
	}
	if depth > maxRoleDepth {
		return fmt.Errorf("%w: roles nest deeper than %d", ErrInvalid, maxRoleDepth)
	}
	return nil
}

// DeleteRole also drops the role's bindings and its use as a parent (cascade).
func (s *Store) DeleteRole(ctx context.Context, org, id uuid.UUID) error {
	tag, err := s.q.Exec(ctx, "DELETE FROM roles WHERE org_id = $1 AND id = $2", org, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
