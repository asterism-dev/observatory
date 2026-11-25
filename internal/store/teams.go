package store

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Teams are the old model's grouping; what is left here serves team VMs' SSH keys and fixtures until the tables go.
type Team struct {
	ID, OrgID   uuid.UUID
	Name        string
	MemberCount int
	CreatedAt   time.Time
}

type TeamMember struct {
	User  User
	Admin bool
}

func (s *Store) CreateTeam(ctx context.Context, orgID uuid.UUID, name string) (Team, error) {
	t := Team{OrgID: orgID, Name: name}
	err := s.q.QueryRow(ctx, "INSERT INTO teams (org_id, name) VALUES ($1, $2) RETURNING id, created_at", orgID, name).Scan(&t.ID, &t.CreatedAt)
	if isUniqueViolation(err) {
		return Team{}, ErrConflict
	}
	return t, err
}

func (s *Store) TeamMembers(ctx context.Context, orgID, teamID uuid.UUID) ([]TeamMember, error) {
	rows, err := s.q.Query(ctx, `
		SELECT u.id, u.subject, u.email, u.name, u.platform_admin, u.created_at, tm.admin
		FROM team_members tm
		JOIN teams t ON t.id = tm.team_id
		JOIN users u ON u.id = tm.user_id
		WHERE t.org_id = $1 AND t.id = $2
		ORDER BY u.name, u.id`, orgID, teamID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (m TeamMember, err error) {
		err = r.Scan(&m.User.ID, &m.User.Subject, &m.User.Email, &m.User.Name, &m.User.PlatformAdmin, &m.User.CreatedAt, &m.Admin)
		return
	})
}

func (s *Store) SetTeamMember(ctx context.Context, orgID, teamID, userID uuid.UUID, admin bool) error {
	return s.InTx(ctx, func(tx *Store) error {
		if err := tx.LockOrg(ctx, orgID); err != nil {
			return err
		}
		// FOR SHARE conflicts with RemoveMember's row lock, so the user can't leave the org mid-insert.
		var one int
		err := tx.q.QueryRow(ctx, "SELECT 1 FROM memberships WHERE org_id = $1 AND user_id = $2 FOR SHARE", orgID, userID).Scan(&one)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotMember
		} else if err != nil {
			return err
		}
		tag, err := tx.q.Exec(ctx, `
			INSERT INTO team_members (team_id, user_id, admin) SELECT id, $3, $4 FROM teams WHERE org_id = $1 AND id = $2
			ON CONFLICT (team_id, user_id) DO UPDATE SET admin = EXCLUDED.admin`, orgID, teamID, userID, admin)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func (s *Store) RemoveTeamMember(ctx context.Context, orgID, teamID, userID uuid.UUID) error {
	tag, err := s.q.Exec(ctx, `
		DELETE FROM team_members WHERE team_id = $2 AND user_id = $3
		AND team_id IN (SELECT id FROM teams WHERE org_id = $1)`, orgID, teamID, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}
