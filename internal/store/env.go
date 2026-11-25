package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/asterism-dev/observatory/internal/egress"
	"github.com/asterism-dev/observatory/internal/proto"
	"github.com/asterism-dev/observatory/internal/seal"
)

var (
	ErrNoAccount         = errors.New("no account given")
	ErrNoMasterKey       = errors.New("no master key configured")
	ErrMasterKeyMismatch = errors.New("org keys are wrapped by a different master key than OBSERVATORY_SECRETS_KEY")
	ErrHostsNeedSecret   = errors.New("only secrets can be bound to hosts")
	ErrValueTooShort     = errors.New("a host-bound secret needs a value of at least 12 bytes")
)

type EnvKind string

const (
	EnvPlain  EnvKind = "env"
	EnvSecret EnvKind = "secret"
)

type EnvScope string

const (
	EnvScopeOrg  EnvScope = "org"
	EnvScopeTeam EnvScope = "team"
	EnvScopeUser EnvScope = "user"
)

// Scope and OwnerID are the old model's, still read by image recipes; Hosts is nil unless the secret is host-bound.
type EnvVar struct {
	ID, OrgID, AccountID uuid.UUID
	Tags                 map[string]string
	Kind                 EnvKind
	Scope                EnvScope
	OwnerID              *uuid.UUID
	Name                 string
	Hosts                []string
	CreatedBy, UpdatedBy uuid.UUID
	CreatedAt, UpdatedAt time.Time
}

const envCols = "id, org_id, coalesce(account_id, '00000000-0000-0000-0000-000000000000'::uuid), tags, kind, scope, coalesce(team_id, user_id), name, hosts, created_by, updated_by, created_at, updated_at"

func scanEnvVar(r pgx.Row) (v EnvVar, err error) {
	err = r.Scan(&v.ID, &v.OrgID, &v.AccountID, &v.Tags, &v.Kind, &v.Scope, &v.OwnerID, &v.Name, &v.Hosts, &v.CreatedBy, &v.UpdatedBy, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return v, err
}

func envOwnerColumns(v EnvVar) (teamID, userID *uuid.UUID) {
	switch v.Scope {
	case EnvScopeTeam:
		return v.OwnerID, nil
	case EnvScopeUser:
		return nil, v.OwnerID
	}
	return nil, nil
}

// bindingColumns validates v's hosts against its kind and value length; placeholder is non-nil when hosts are set.
func bindingColumns(v EnvVar, value string) (hosts []string, placeholder *string, err error) {
	if len(v.Hosts) == 0 {
		return nil, nil, nil
	}
	if v.Kind != EnvSecret {
		return nil, nil, ErrHostsNeedSecret
	}
	if len(value) < egress.MinValueLen {
		return nil, nil, ErrValueTooShort
	}
	hosts, err = egress.NormalizeHosts(v.Hosts)
	if err != nil {
		return nil, nil, err
	}
	p, err := egress.NewPlaceholder()
	if err != nil {
		return nil, nil, err
	}
	return hosts, &p, nil
}

// orgKey returns the org's data key, creating it on first use.
func (s *Store) orgKey(ctx context.Context, org uuid.UUID) (seal.Key, error) {
	if s.master == nil {
		return seal.Key{}, ErrNoMasterKey
	}
	load := func() (seal.Key, error) {
		var masterID string
		var nonce, wrapped []byte
		if err := s.q.QueryRow(ctx, "SELECT master_key_id, nonce, wrapped FROM org_keys WHERE org_id = $1", org).Scan(&masterID, &nonce, &wrapped); err != nil {
			return seal.Key{}, err
		}
		if masterID != s.master.ID() {
			return seal.Key{}, ErrMasterKeyMismatch
		}
		raw, err := seal.Open(*s.master, nonce, wrapped, org[:])
		if err != nil {
			return seal.Key{}, err
		}
		if len(raw) != len(seal.Key{}) {
			return seal.Key{}, errors.New("org key has wrong length")
		}
		return seal.Key(raw), nil
	}
	k, err := load()
	if !errors.Is(err, pgx.ErrNoRows) {
		return k, err
	}
	var fresh seal.Key
	if _, err := rand.Read(fresh[:]); err != nil {
		return seal.Key{}, err
	}
	nonce, wrapped, err := seal.Seal(*s.master, fresh[:], org[:])
	if err != nil {
		return seal.Key{}, err
	}
	if _, err := s.q.Exec(ctx, `
		INSERT INTO org_keys (org_id, master_key_id, nonce, wrapped) VALUES ($1, $2, $3, $4) ON CONFLICT DO NOTHING`,
		org, s.master.ID(), nonce, wrapped); err != nil {
		return seal.Key{}, err
	}
	return load()
}

// CheckMasterKey fails if any org key was wrapped by another master key, so a wrong key can't split the hierarchy.
func (s *Store) CheckMasterKey(ctx context.Context) error {
	if s.master == nil {
		return ErrNoMasterKey
	}
	var other bool
	if err := s.q.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM org_keys WHERE master_key_id <> $1) OR EXISTS (SELECT 1 FROM hub_secrets WHERE key_id <> $1) OR EXISTS (SELECT 1 FROM disk_exports WHERE key_id <> $1)", s.master.ID()).Scan(&other); err != nil {
		return err
	}
	if other {
		return ErrMasterKeyMismatch
	}
	return nil
}

// envAAD binds the kind too, so flipping a secret to env in the database can't make the hub reveal it.
func envAAD(org, id uuid.UUID, kind EnvKind) []byte {
	return append(append(org[:len(org):len(org)], id[:]...), kind...)
}

// lockEnvOwner keeps a private variable's owner from being removed from the org before the write commits.
func (s *Store) lockEnvOwner(ctx context.Context, v EnvVar) error {
	if v.Scope != EnvScopeUser {
		return nil
	}
	var one int
	err := s.q.QueryRow(ctx, "SELECT 1 FROM memberships WHERE org_id = $1 AND user_id = $2 FOR SHARE", v.OrgID, v.OwnerID).Scan(&one)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (s *Store) EnvVars(ctx context.Context, account uuid.UUID) ([]EnvVar, error) {
	return s.envVars(ctx, "account_id = $1", account)
}

// ImageEnvVars lists the variables of image's account, which its recipe may still name by old-model scope.
func (s *Store) ImageEnvVars(ctx context.Context, image uuid.UUID) ([]EnvVar, error) {
	return s.envVars(ctx, "account_id = (SELECT account_id FROM images WHERE id = $1)", image)
}

func (s *Store) envVars(ctx context.Context, col string, id uuid.UUID) ([]EnvVar, error) {
	rows, err := s.q.Query(ctx, "SELECT "+envCols+" FROM env_vars WHERE "+col+" ORDER BY name, id", id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (EnvVar, error) { return scanEnvVar(r) })
}

func (s *Store) EnvVar(ctx context.Context, account, id uuid.UUID) (EnvVar, error) {
	return scanEnvVar(s.q.QueryRow(ctx, "SELECT "+envCols+" FROM env_vars WHERE account_id = $1 AND id = $2", account, id))
}

// SetEnvTags replaces the tags of account's variable id.
func (s *Store) SetEnvTags(ctx context.Context, account, id uuid.UUID, tags map[string]string) (EnvVar, error) {
	return scanEnvVar(s.q.QueryRow(ctx, "UPDATE env_vars SET tags = $3 WHERE account_id = $1 AND id = $2 RETURNING "+envCols, account, id, tags))
}

func (s *Store) EnvValue(ctx context.Context, v EnvVar) (string, error) {
	key, err := s.orgKey(ctx, v.OrgID)
	if err != nil {
		return "", err
	}
	var nonce, ct []byte
	err = s.q.QueryRow(ctx, "SELECT nonce, ciphertext FROM env_vars WHERE org_id = $1 AND id = $2", v.OrgID, v.ID).Scan(&nonce, &ct)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	} else if err != nil {
		return "", err
	}
	plain, err := seal.Open(key, nonce, ct, envAAD(v.OrgID, v.ID, v.Kind))
	return string(plain), err
}

func (s *Store) CreateEnvVar(ctx context.Context, v EnvVar, value string) (EnvVar, error) {
	if v.Tags == nil {
		v.Tags = map[string]string{}
	}
	err := s.InTx(ctx, func(tx *Store) error {
		if v.AccountID == uuid.Nil {
			return ErrNoAccount
		}
		key, err := tx.orgKey(ctx, v.OrgID)
		if err != nil {
			return err
		}
		v.ID = uuid.New()
		hosts, placeholder, err := bindingColumns(v, value)
		if err != nil {
			return err
		}
		nonce, ct, err := seal.Seal(key, []byte(value), envAAD(v.OrgID, v.ID, v.Kind))
		if err != nil {
			return err
		}
		v.Scope, v.OwnerID = EnvScopeOrg, nil
		err = tx.q.QueryRow(ctx, `
			INSERT INTO env_vars (id, org_id, account_id, tags, kind, scope, name, nonce, ciphertext, created_by, updated_by, hosts, placeholder)
			VALUES ($1, $2, $3, $4, $5, 'org', $6, $7, $8, $9, $9, $10, $11) RETURNING created_at, updated_at`,
			v.ID, v.OrgID, v.AccountID, v.Tags, v.Kind, v.Name, nonce, ct, v.CreatedBy, hosts, placeholder).Scan(&v.CreatedAt, &v.UpdatedAt)
		if isUniqueViolation(err) {
			return ErrConflict
		}
		return err
	})
	if err != nil {
		return EnvVar{}, err
	}
	v.UpdatedBy = v.CreatedBy
	return v, nil
}

// ErrStale means the variable changed since the caller loaded and authorized it.
var ErrStale = errors.New("changed concurrently, reload")

// envGuard matches a row only while it still has the account and kind of old, the state the caller checked.
const envGuard = "account_id = $1 AND id = $2 AND kind = $3"

func envGuardArgs(old EnvVar, rest ...any) []any {
	return append([]any{old.AccountID, old.ID, old.Kind}, rest...)
}

// UpdateEnvVar sets name, kind, hosts and updated_by from v if the row still matches old, hosts included so a stale write cannot unbind or rebind; a nil value keeps the stored value.
func (s *Store) UpdateEnvVar(ctx context.Context, old, v EnvVar, value *string) error {
	if len(v.Hosts) > 0 && v.Kind != EnvSecret {
		return ErrHostsNeedSecret
	}
	return s.InTx(ctx, func(tx *Store) error {
		if value == nil && (v.Kind != old.Kind || len(v.Hosts) > 0) {
			// The kind is in the AAD, so the kept value is re-sealed; the lock keeps it from changing meanwhile. Binding needs the plain value for the length check.
			var nonce, ct []byte
			err := tx.q.QueryRow(ctx, "SELECT nonce, ciphertext FROM env_vars WHERE "+envGuard+" FOR UPDATE", envGuardArgs(old)...).Scan(&nonce, &ct)
			if errors.Is(err, pgx.ErrNoRows) {
				return tx.envWriteResult(ctx, old, 0, nil)
			} else if err != nil {
				return err
			}
			key, err := tx.orgKey(ctx, old.OrgID)
			if err != nil {
				return err
			}
			plain, err := seal.Open(key, nonce, ct, envAAD(old.OrgID, old.ID, old.Kind))
			if err != nil {
				return err
			}
			kept := string(plain)
			value = &kept
		}
		var plain string
		if value != nil {
			plain = *value
		}
		hosts, placeholder, err := bindingColumns(v, plain)
		if err != nil {
			return err
		}
		var nonce, ct []byte
		if value != nil {
			key, err := tx.orgKey(ctx, old.OrgID)
			if err != nil {
				return err
			}
			if nonce, ct, err = seal.Seal(key, []byte(*value), envAAD(old.OrgID, old.ID, v.Kind)); err != nil {
				return err
			}
		}
		tag, err := tx.q.Exec(ctx, `
			UPDATE env_vars SET name = $4, kind = $5, updated_by = $6, updated_at = now(),
			  nonce = coalesce($7, nonce), ciphertext = coalesce($8, ciphertext),
			  hosts = $9, placeholder = CASE WHEN $9::text[] IS NULL THEN placeholder ELSE coalesce(placeholder, $10) END
			WHERE `+envGuard+" AND hosts IS NOT DISTINCT FROM $11", envGuardArgs(old, v.Name, v.Kind, v.UpdatedBy, nonce, ct, hosts, placeholder, old.Hosts)...)
		return tx.envWriteResult(ctx, old, tag.RowsAffected(), err)
	})
}

// DeleteEnvVar deletes old if the row still matches it.
func (s *Store) DeleteEnvVar(ctx context.Context, old EnvVar) error {
	tag, err := s.q.Exec(ctx, "DELETE FROM env_vars WHERE "+envGuard, envGuardArgs(old)...)
	return s.envWriteResult(ctx, old, tag.RowsAffected(), err)
}

func (s *Store) envWriteResult(ctx context.Context, old EnvVar, rows int64, err error) error {
	return s.guardedWriteResult(ctx, "env_vars", old.OrgID, old.ID, rows, err)
}

// guardedWriteResult tells a guarded write that matched no row apart: ErrStale if the row still exists, else ErrNotFound.
func (s *Store) guardedWriteResult(ctx context.Context, table string, org, id uuid.UUID, rows int64, err error) error {
	switch {
	case isUniqueViolation(err):
		return ErrConflict
	case err != nil:
		return err
	case rows > 0:
		return nil
	}
	var exists bool
	if err := s.q.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+table+" WHERE org_id = $1 AND id = $2)", org, id).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return ErrStale
	}
	return ErrNotFound
}

// ResolveVMEnv returns the decrypted variables of v's account, host-bound secrets as placeholders, plus those secrets (sorted by name) with their real values.
func (s *Store) ResolveVMEnv(ctx context.Context, v VM) (env map[string]string, bound []proto.HostBoundSecret, err error) {
	env = map[string]string{}
	rows, err := s.q.Query(ctx, `SELECT id, kind, name, nonce, ciphertext, hosts, coalesce(placeholder, '') FROM env_vars
		WHERE account_id = $1 AND org_id = $2 ORDER BY name`, v.AccountID, v.OrgID)
	if err != nil {
		return nil, nil, err
	}
	type row struct {
		id          uuid.UUID
		kind        EnvKind
		name        string
		nonce, ct   []byte
		hosts       []string
		placeholder string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (x row, err error) {
		err = r.Scan(&x.id, &x.kind, &x.name, &x.nonce, &x.ct, &x.hosts, &x.placeholder)
		return
	})
	if err != nil || len(list) == 0 {
		return env, nil, err
	}
	key, err := s.orgKey(ctx, v.OrgID)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range list {
		plain, err := seal.Open(key, r.nonce, r.ct, envAAD(v.OrgID, r.id, r.kind))
		if err != nil {
			return nil, nil, fmt.Errorf("decrypt env var %s: %w", r.id, err)
		}
		if len(r.hosts) == 0 {
			env[r.name] = string(plain)
			continue
		}
		env[r.name] = r.placeholder
		bound = append(bound, proto.HostBoundSecret{ID: r.id.String(), Name: r.name, Placeholder: r.placeholder, Value: string(plain), Hosts: r.hosts})
	}
	return env, bound, nil
}
