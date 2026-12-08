package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

var (
	ErrNotFound     = errors.New("not found")
	ErrForbidden    = errors.New("forbidden")
	ErrConflict     = errors.New("conflict")
	ErrQuota        = errors.New("subscriber quota exceeded")
	ErrUnauthorized = errors.New("unauthorized")
	ErrInvalidInput = errors.New("invalid input")
	ErrCapability   = errors.New("missing capability")
)

type Role string

const (
	RoleSubscriber Role = "subscriber"
	RoleAdmin      Role = "admin"
)

type Account struct {
	ID                  uint64
	Domain              string
	Login               string
	Password            string
	Algorithm           string
	Role                Role
	OwnerID             sql.NullInt64
	CanCreateAdmins     bool
	CanGrantAdminCreate bool
	SubscriberQuota     sql.NullInt64
	Comment             string
	Activated           bool
	DeletedAt           sql.NullTime
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// AccountNode is a lightweight domain-tree row used by the domain-cap guard:
// only id / owner / quota are needed to compute nested (non-additive) capacity.
type AccountNode struct {
	ID    uint64
	Owner sql.NullInt64
	Quota sql.NullInt64
}

type Store struct {
	db *sql.DB
}

func Open(dsn string) (*Store, error) {
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(25)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(time.Hour)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) DB() *sql.DB { return s.db }

const accountCols = `id, domain, login, password, algorithm, role, owner_id,
  can_create_admins, can_grant_admin_create, subscriber_quota, comment, activated,
  deleted_at, created_at, updated_at`

func scanAccount(row interface{ Scan(dest ...any) error }) (Account, error) {
	var a Account
	var role string
	err := row.Scan(
		&a.ID, &a.Domain, &a.Login, &a.Password, &a.Algorithm, &role, &a.OwnerID,
		&a.CanCreateAdmins, &a.CanGrantAdminCreate, &a.SubscriberQuota, &a.Comment, &a.Activated,
		&a.DeletedAt, &a.CreatedAt, &a.UpdatedAt,
	)
	if err != nil {
		return Account{}, err
	}
	a.Role = Role(role)
	return a, nil
}

func (s *Store) GetByLoginDomain(ctx context.Context, login, domain string) (Account, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT `+accountCols+`
FROM accounts
WHERE login = ? AND domain = ? AND deleted_at IS NULL
LIMIT 1`, login, domain)
	a, err := scanAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	return a, err
}

func (s *Store) GetByID(ctx context.Context, id uint64) (Account, error) {
	row := s.db.QueryRowContext(ctx, `
SELECT `+accountCols+`
FROM accounts WHERE id = ? AND deleted_at IS NULL LIMIT 1`, id)
	a, err := scanAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrNotFound
	}
	return a, err
}

// InBranch reports whether targetID is actorID or a descendant via owner_id.
func (s *Store) InBranch(ctx context.Context, actorID, targetID uint64) (bool, error) {
	if actorID == targetID {
		return true, nil
	}
	var one int
	err := s.db.QueryRowContext(ctx, `
WITH RECURSIVE branch AS (
  SELECT id FROM accounts WHERE id = ? AND deleted_at IS NULL
  UNION ALL
  SELECT a.id FROM accounts a
  INNER JOIN branch b ON a.owner_id = b.id
  WHERE a.deleted_at IS NULL
)
SELECT 1 FROM branch WHERE id = ? LIMIT 1`, actorID, targetID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) ListBranch(ctx context.Context, actorID uint64) ([]Account, error) {
	rows, err := s.db.QueryContext(ctx, `
WITH RECURSIVE branch AS (
  SELECT id FROM accounts WHERE id = ? AND deleted_at IS NULL
  UNION ALL
  SELECT a.id FROM accounts a
  INNER JOIN branch b ON a.owner_id = b.id
  WHERE a.deleted_at IS NULL
)
SELECT `+accountCols+`
FROM accounts
WHERE id IN (SELECT id FROM branch)
ORDER BY role DESC, login ASC`, actorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Account
	for rows.Next() {
		a, err := scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) CountDirectSubscribers(ctx context.Context, ownerID uint64) (int, error) {
	// Direct children only (tree UI / child_count). Quota used/allocated use CountDescendants.
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM accounts
WHERE owner_id = ? AND deleted_at IS NULL`, ownerID).Scan(&n)
	return n, err
}

// CountDescendants counts all non-deleted accounts in the owner_id subtree (any depth).
func (s *Store) CountDescendants(ctx context.Context, ownerID uint64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
WITH RECURSIVE tree AS (
  SELECT id FROM accounts WHERE owner_id = ? AND deleted_at IS NULL
  UNION ALL
  SELECT a.id FROM accounts a
  INNER JOIN tree t ON a.owner_id = t.id
  WHERE a.deleted_at IS NULL
)
SELECT COUNT(*) FROM tree`, ownerID).Scan(&n)
	return n, err
}

// SumDirectAdminQuotas sums remaining finite capacity on direct child admins:
// GREATEST(0, child.quota − CountDescendants(child)). Nested accounts under a child
// already appear in CountDescendants(owner); this is only the still-unfilled reservation.
func (s *Store) SumDirectAdminQuotas(ctx context.Context, ownerID uint64) (int, error) {
	return s.sumRemainingDirectAdminQuotas(ctx, ownerID, 0)
}

// SumDirectAdminQuotasExcept is SumDirectAdminQuotas excluding one direct child (for patch).
func (s *Store) SumDirectAdminQuotasExcept(ctx context.Context, ownerID, exceptID uint64) (int, error) {
	return s.sumRemainingDirectAdminQuotas(ctx, ownerID, exceptID)
}

func (s *Store) sumRemainingDirectAdminQuotas(ctx context.Context, ownerID, exceptID uint64) (int, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, subscriber_quota FROM accounts
WHERE owner_id = ? AND role = 'admin' AND deleted_at IS NULL
  AND subscriber_quota IS NOT NULL AND id <> ?`, ownerID, exceptID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		var id uint64
		var quota int
		if err := rows.Scan(&id, &quota); err != nil {
			return 0, err
		}
		usedUnder, err := s.CountDescendants(ctx, id)
		if err != nil {
			return 0, err
		}
		rem := quota - usedUnder
		if rem > 0 {
			total += rem
		}
	}
	return total, rows.Err()
}

// CountDomainAccounts counts non-deleted accounts for a SIP domain.
func (s *Store) CountDomainAccounts(ctx context.Context, domain string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM accounts
WHERE domain = ? AND deleted_at IS NULL`, domain).Scan(&n)
	return n, err
}

// SumDomainAdminQuotas sums finite subscriber_quota on all non-deleted admins in a domain.
func (s *Store) SumDomainAdminQuotas(ctx context.Context, domain string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(SUM(subscriber_quota), 0) FROM accounts
WHERE domain = ? AND role = 'admin' AND deleted_at IS NULL AND subscriber_quota IS NOT NULL`, domain).Scan(&n)
	return n, err
}

// SumDomainAdminQuotasExcept is SumDomainAdminQuotas excluding one account id.
func (s *Store) SumDomainAdminQuotasExcept(ctx context.Context, domain string, exceptID uint64) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(SUM(subscriber_quota), 0) FROM accounts
WHERE domain = ? AND role = 'admin' AND deleted_at IS NULL
  AND subscriber_quota IS NOT NULL AND id <> ?`, domain, exceptID).Scan(&n)
	return n, err
}

// ListDomainAccountNodes returns id/owner/quota of non-deleted accounts for a
// domain, so the guard can reason about the quota tree without double-counting
// nested (child) admin limits.
func (s *Store) ListDomainAccountNodes(ctx context.Context, domain string) ([]AccountNode, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, owner_id, subscriber_quota FROM accounts
WHERE domain = ? AND deleted_at IS NULL`, domain)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AccountNode
	for rows.Next() {
		var n AccountNode
		if err := rows.Scan(&n.ID, &n.Owner, &n.Quota); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ChildRow is a direct child plus child totals (all roles / subscribers only).
type ChildRow struct {
	Account
	ChildCount               int
	SubscriberCount          int
	AllocatedSubscriberQuota int
}

// ListChildren returns direct children of parentID (must be in actor branch).
// parentID must equal actorID or a descendant of actorID.
func (s *Store) ListChildren(ctx context.Context, actorID, parentID uint64) ([]ChildRow, error) {
	ok, err := s.InBranch(ctx, actorID, parentID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrForbidden
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT a.id, a.domain, a.login, a.password, a.algorithm, a.role, a.owner_id,
  a.can_create_admins, a.can_grant_admin_create, a.subscriber_quota, a.comment, a.activated,
  a.deleted_at, a.created_at, a.updated_at,
  (SELECT COUNT(*) FROM accounts c WHERE c.owner_id = a.id AND c.deleted_at IS NULL) AS child_count
FROM accounts a
WHERE a.owner_id = ? AND a.deleted_at IS NULL
ORDER BY a.role DESC, a.login ASC`, parentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ChildRow
	for rows.Next() {
		var a Account
		var role string
		var childCount int
		err := rows.Scan(
			&a.ID, &a.Domain, &a.Login, &a.Password, &a.Algorithm, &role, &a.OwnerID,
			&a.CanCreateAdmins, &a.CanGrantAdminCreate, &a.SubscriberQuota, &a.Comment, &a.Activated,
			&a.DeletedAt, &a.CreatedAt, &a.UpdatedAt, &childCount,
		)
		if err != nil {
			return nil, err
		}
		a.Role = Role(role)
		subCount, err := s.CountDescendants(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		allocated, err := s.SumDirectAdminQuotas(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		out = append(out, ChildRow{
			Account:                  a,
			ChildCount:               childCount,
			SubscriberCount:          subCount,
			AllocatedSubscriberQuota: allocated,
		})
	}
	return out, rows.Err()
}

type CreateAccountInput struct {
	Domain              string
	Login               string
	PasswordHash        string
	Algorithm           string
	Role                Role
	OwnerID             uint64
	CanCreateAdmins     bool
	CanGrantAdminCreate bool
	SubscriberQuota     *int
	Comment             string
	Activated           bool
}

func (s *Store) CreateAccount(ctx context.Context, in CreateAccountInput) (Account, error) {
	if strings.TrimSpace(in.Login) == "" || strings.TrimSpace(in.Domain) == "" {
		return Account{}, ErrInvalidInput
	}
	var quota any
	if in.SubscriberQuota != nil {
		quota = *in.SubscriberQuota
	} else {
		quota = nil
	}
	res, err := s.db.ExecContext(ctx, `
INSERT INTO accounts (
  domain, login, password, algorithm, role, owner_id,
  can_create_admins, can_grant_admin_create, subscriber_quota, comment, activated
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.Domain, in.Login, in.PasswordHash, in.Algorithm, string(in.Role), in.OwnerID,
		in.CanCreateAdmins, in.CanGrantAdminCreate, quota, in.Comment, in.Activated,
	)
	if err != nil {
		if strings.Contains(err.Error(), "Duplicate") {
			return Account{}, ErrConflict
		}
		return Account{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Account{}, err
	}
	return s.GetByID(ctx, uint64(id))
}

type PatchAdminInput struct {
	CanCreateAdmins     *bool
	CanGrantAdminCreate *bool
	SubscriberQuota     **int // nil = omit; pointer to nil = clear unlimited; pointer to int = set
	Comment             *string
	Activated           *bool
	PasswordHash        *string
	Algorithm           *string
	DemoteToSubscriber  bool
}

func (s *Store) PatchAccount(ctx context.Context, id uint64, in PatchAdminInput) (Account, error) {
	cur, err := s.GetByID(ctx, id)
	if err != nil {
		return Account{}, err
	}
	role := cur.Role
	canCreate := cur.CanCreateAdmins
	canGrant := cur.CanGrantAdminCreate
	quota := cur.SubscriberQuota
	comment := cur.Comment
	activated := cur.Activated
	password := cur.Password
	algo := cur.Algorithm

	if in.DemoteToSubscriber {
		role = RoleSubscriber
		canCreate = false
		canGrant = false
		quota = sql.NullInt64{}
	}
	if in.CanCreateAdmins != nil {
		canCreate = *in.CanCreateAdmins
	}
	if in.CanGrantAdminCreate != nil {
		canGrant = *in.CanGrantAdminCreate
	}
	if in.SubscriberQuota != nil {
		if *in.SubscriberQuota == nil {
			quota = sql.NullInt64{}
		} else {
			quota = sql.NullInt64{Int64: int64(**in.SubscriberQuota), Valid: true}
		}
	}
	if in.Comment != nil {
		comment = *in.Comment
	}
	if in.Activated != nil {
		activated = *in.Activated
	}
	if in.PasswordHash != nil {
		password = *in.PasswordHash
	}
	if in.Algorithm != nil {
		algo = *in.Algorithm
	}

	_, err = s.db.ExecContext(ctx, `
UPDATE accounts SET
  role = ?, can_create_admins = ?, can_grant_admin_create = ?,
  subscriber_quota = ?, comment = ?, activated = ?, password = ?, algorithm = ?
WHERE id = ? AND deleted_at IS NULL`,
		string(role), canCreate, canGrant, nullInt(quota), comment, activated, password, algo, id,
	)
	if err != nil {
		return Account{}, err
	}
	return s.GetByID(ctx, id)
}

func nullInt(v sql.NullInt64) any {
	if !v.Valid {
		return nil
	}
	return v.Int64
}

func (s *Store) SoftDelete(ctx context.Context, id uint64) error {
	res, err := s.db.ExecContext(ctx, `
UPDATE accounts SET deleted_at = UTC_TIMESTAMP(3), activated = 0
WHERE id = ? AND deleted_at IS NULL`, id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CreateSession(ctx context.Context, accountID uint64, ttl time.Duration) (token string, expires time.Time, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	token = hex.EncodeToString(b)
	expires = time.Now().UTC().Add(ttl)
	_, err = s.db.ExecContext(ctx, `
INSERT INTO admin_sessions (token, account_id, expires_at) VALUES (?, ?, ?)`,
		token, accountID, expires)
	return token, expires, err
}

func (s *Store) AccountByToken(ctx context.Context, token string) (Account, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return Account{}, ErrUnauthorized
	}
	row := s.db.QueryRowContext(ctx, `
SELECT a.id, a.domain, a.login, a.password, a.algorithm, a.role, a.owner_id,
  a.can_create_admins, a.can_grant_admin_create, a.subscriber_quota, a.comment, a.activated,
  a.deleted_at, a.created_at, a.updated_at
FROM admin_sessions s
INNER JOIN accounts a ON a.id = s.account_id
WHERE s.token = ? AND s.expires_at > UTC_TIMESTAMP(3)
  AND a.deleted_at IS NULL AND a.activated = 1
LIMIT 1`, token)
	a, err := scanAccount(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Account{}, ErrUnauthorized
	}
	return a, err
}

func (s *Store) DeleteSession(ctx context.Context, token string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM admin_sessions WHERE token = ?`, token)
	return err
}

func (s *Store) RequireAdmin(a Account) error {
	if a.Role != RoleAdmin {
		return ErrForbidden
	}
	if !a.Activated {
		return ErrForbidden
	}
	return nil
}

func FormatIdentity(a Account) string {
	return fmt.Sprintf("%s@%s", a.Login, a.Domain)
}
