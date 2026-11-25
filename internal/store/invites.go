package store

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

var (
	ErrInviteInvalid = errors.New("invalid invite")
	ErrAlreadyMember = errors.New("already a member")
)

// InviteBinding is a binding the invitee gets in Account on accept: a built-in role or RoleID.
type InviteBinding struct {
	Account uuid.UUID  `json:"account"`
	Builtin string     `json:"builtin,omitempty"`
	RoleID  *uuid.UUID `json:"roleId,omitempty"`
}

type Invite struct {
	ID, OrgID, CreatedBy uuid.UUID
	Role                 Role
	Bindings             []InviteBinding
	CreatedAt, ExpiresAt time.Time
}

const inviteColumns = "id, org_id, created_by, role, bindings, created_at, expires_at"

func scanInvite(row pgx.Row) (Invite, error) {
	var i Invite
	err := row.Scan(&i.ID, &i.OrgID, &i.CreatedBy, &i.Role, &i.Bindings, &i.CreatedAt, &i.ExpiresAt)
	return i, err
}

// CreateInvite stores an invite; without bindings the invitee becomes a member of the org's default account.
func (s *Store) CreateInvite(ctx context.Context, orgID uuid.UUID, role Role, by uuid.UUID, ttl time.Duration, bindings ...InviteBinding) (string, Invite, error) {
	var personal bool
	err := s.q.QueryRow(ctx, "SELECT personal_for IS NOT NULL FROM orgs WHERE id = $1", orgID).Scan(&personal)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", Invite{}, ErrNotFound
	case err != nil:
		return "", Invite{}, err
	case personal:
		return "", Invite{}, ErrPersonalOrg
	}
	for _, b := range bindings {
		var one int
		if err := s.q.QueryRow(ctx, `SELECT 1 FROM accounts WHERE org_id = $1 AND id = $2
			AND ($3::uuid IS NULL OR EXISTS (SELECT 1 FROM roles WHERE org_id = $1 AND id = $3))`, orgID, b.Account, b.RoleID).Scan(&one); errors.Is(err, pgx.ErrNoRows) {
			return "", Invite{}, fmt.Errorf("%w: unknown account or role", ErrInvalid)
		} else if err != nil {
			return "", Invite{}, err
		}
	}
	if bindings == nil {
		bindings = []InviteBinding{}
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", Invite{}, err
	}
	token := "obsinv_" + base64.RawURLEncoding.EncodeToString(raw)
	inv, err := scanInvite(s.q.QueryRow(ctx, `
		INSERT INTO invites (org_id, token_hash, role, created_by, expires_at, bindings)
		VALUES ($1, $2, $3, $4, now() + make_interval(secs => $5), $6)
		RETURNING `+inviteColumns, orgID, hashToken(token), role, by, ttl.Seconds(), bindings))
	if err != nil {
		return "", Invite{}, err
	}
	return token, inv, nil
}

// Invites lists the org's invites that can still be accepted.
func (s *Store) Invites(ctx context.Context, orgID uuid.UUID) ([]Invite, error) {
	rows, err := s.q.Query(ctx, `
		SELECT `+inviteColumns+` FROM invites
		WHERE org_id = $1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > now()
		ORDER BY created_at DESC, id`, orgID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Invite, error) { return scanInvite(r) })
}

func (s *Store) RevokeInvite(ctx context.Context, orgID, id uuid.UUID) error {
	tag, err := s.q.Exec(ctx, `
		UPDATE invites SET revoked_at = now()
		WHERE id = $1 AND org_id = $2 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > now()`, id, orgID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// AcceptInvite consumes the invite, adds the user and applies its bindings; on ErrAlreadyMember the invite stays usable.
// Callers must check the invite's creator may still issue it before committing.
func (s *Store) AcceptInvite(ctx context.Context, token string, userID uuid.UUID) (Org, Invite, error) {
	var (
		org Org
		inv Invite
	)
	err := s.InTx(ctx, func(tx *Store) error {
		var err error
		inv, err = scanInvite(tx.q.QueryRow(ctx, `
			UPDATE invites SET used_at = now(), used_by = $2
			WHERE token_hash = $1 AND used_at IS NULL AND revoked_at IS NULL AND expires_at > now()
			RETURNING `+inviteColumns, hashToken(token), userID))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrInviteInvalid
		}
		if err != nil {
			return err
		}
		tag, err := tx.q.Exec(ctx, `
			INSERT INTO memberships (org_id, user_id, role) VALUES ($1, $2, $3)
			ON CONFLICT (org_id, user_id) DO NOTHING`, inv.OrgID, userID, inv.Role)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrAlreadyMember
		}
		bindings := inv.Bindings
		if len(bindings) == 0 {
			var def uuid.UUID
			if err := tx.q.QueryRow(ctx, "SELECT id FROM accounts WHERE org_id = $1 AND team_id IS NULL AND name = 'default'", inv.OrgID).Scan(&def); err != nil {
				return err
			}
			bindings = []InviteBinding{{Account: def, Builtin: "member"}}
		}
		for _, b := range bindings {
			// An account or role deleted since the invite was made voids it.
			tag, err := tx.q.Exec(ctx, `INSERT INTO account_bindings (account_id, user_id, builtin, role_id)
				SELECT a.id, $2, nullif($3, ''), $4 FROM accounts a WHERE a.id = $1 AND a.org_id = $5
					AND ($4::uuid IS NULL OR EXISTS (SELECT 1 FROM roles WHERE org_id = $5 AND id = $4))`, b.Account, userID, b.Builtin, b.RoleID, inv.OrgID)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrInviteInvalid
			}
		}
		org.ID = inv.OrgID
		return tx.q.QueryRow(ctx, "SELECT name, personal_for IS NOT NULL, created_at FROM orgs WHERE id = $1", org.ID).
			Scan(&org.Name, &org.Personal, &org.CreatedAt)
	})
	if err != nil {
		return Org{}, Invite{}, err
	}
	return org, inv, nil
}
