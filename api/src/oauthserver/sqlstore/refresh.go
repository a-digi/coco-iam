package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/a-digi/coco-iam/src/oauthserver"
	"github.com/a-digi/coco-iam/src/oauthserver/entity"
	"github.com/a-digi/coco-iam/src/oauthserver/tokenid"
	"github.com/google/uuid"
)

// RefreshRepo persists opaque refresh tokens. token_hash is the
// SHA-256 of the raw token; the raw value never leaves the
// process after Mint returns.
//
// Two modes:
//   - Single-DB (resolve == nil): all operations hit mainDB directly.
//     Used by tests and the legacy code path.
//   - Multi-DB (resolve != nil): each token is stored in the per-org
//     DB returned by resolve(orgID). knownOrgIDs enumerates all orgs
//     for scan-based routing. appResolve maps appID to orgID.
type RefreshRepo struct {
	mainDB      *sql.DB                             // sole DB in single-DB mode
	resolve     func(orgID string) (*sql.DB, error) // nil = single-DB mode
	knownOrgIDs func() []string                     // enumerates all org IDs for scan routing
	appResolve  func(appID string) (string, error)  // nil = use scan routing on Mint
	Now         func() time.Time
}

// NewRefreshRepo constructs a RefreshRepo over the given DB
// (single-DB mode). Kept for backward compatibility with tests.
func NewRefreshRepo(db *sql.DB) *RefreshRepo {
	return &RefreshRepo{mainDB: db, resolve: nil, Now: time.Now}
}

// NewRefreshRepoWithResolver returns a RefreshRepo that routes tokens
// to per-org DBs via the routing index in mainDB.
func NewRefreshRepoWithResolver(mainDB *sql.DB, resolve func(orgID string) (*sql.DB, error)) *RefreshRepo {
	return &RefreshRepo{mainDB: mainDB, resolve: resolve, Now: time.Now}
}

// NewRefreshRepoWithOrgResolver returns a RefreshRepo that routes tokens
// to per-org DBs via knownOrgIDs scan. appResolve maps appID to orgID on
// Mint. mainDB is not used in this mode.
func NewRefreshRepoWithOrgResolver(resolve func(orgID string) (*sql.DB, error), knownOrgIDs func() []string, appResolve func(appID string) (string, error)) *RefreshRepo {
	return &RefreshRepo{resolve: resolve, knownOrgIDs: knownOrgIDs, appResolve: appResolve, Now: time.Now}
}

// Mint generates a new refresh token, persists its hash, and
// returns the raw value the caller ships to the client.
func (r *RefreshRepo) Mint(ctx context.Context, clientRowID, applicationID, userID string, scopes []string, ttl time.Duration) (string, *entity.RefreshToken, error) {
	raw, rt, err := r.newRefreshToken(clientRowID, applicationID, userID, scopes, ttl)
	if err != nil {
		return "", nil, err
	}
	tokenDB, err := r.tokenDBByApplication(ctx, applicationID)
	if err != nil {
		return "", nil, err
	}
	if err := insertRefresh(ctx, tokenDB, rt); err != nil {
		return "", nil, err
	}
	return raw, rt, nil
}

func (r *RefreshRepo) newRefreshToken(clientRowID, applicationID, userID string, scopes []string, ttl time.Duration) (string, *entity.RefreshToken, error) {
	if ttl <= 0 {
		ttl = 14 * 24 * time.Hour
	}
	raw, err := tokenid.Generate(0)
	if err != nil {
		return "", nil, fmt.Errorf("sqlstore: refresh mint: %w", err)
	}
	now := r.Now().UTC()
	return raw, &entity.RefreshToken{
		ID:            uuid.New().String(),
		TokenHash:     tokenid.Hash(raw),
		ClientRowID:   clientRowID,
		ApplicationID: applicationID,
		UserID:        userID,
		Scopes:        scopes,
		IssuedAt:      now.Format(time.RFC3339Nano),
		ExpiresAt:     now.Add(ttl).Format(time.RFC3339Nano),
	}, nil
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func insertRefresh(ctx context.Context, db execer, rt *entity.RefreshToken) error {
	scopesJSON, _ := json.Marshal(rt.Scopes)
	if _, err := db.ExecContext(ctx,
		`INSERT INTO oauth_refresh_tokens
		 (id, token_hash, client_row_id, application_id, user_id, scopes, issued_at, expires_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		rt.ID, rt.TokenHash, rt.ClientRowID, rt.ApplicationID, rt.UserID, string(scopesJSON),
		rt.IssuedAt, rt.ExpiresAt,
	); err != nil {
		return fmt.Errorf("sqlstore: insert refresh: %w", err)
	}
	return nil
}

// FindUnconsumed returns the row matching the raw token, but
// only if it's still active (not consumed, not expired).
// Detects replay: a row that's already revoked AND has a
// non-empty replaced_by_id signals "this raw value was used to
// rotate", and any further use returns ErrReplayDetected together
// with the row, so the caller can end the whole family.
func (r *RefreshRepo) FindUnconsumed(ctx context.Context, raw string) (*entity.RefreshToken, error) {
	hash := tokenid.Hash(raw)

	tokenDB, err := r.tokenDBByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, entity.ErrRefreshNotFound) {
			return nil, entity.ErrRefreshNotFound
		}
		return nil, err
	}

	row := tokenDB.QueryRowContext(ctx,
		`SELECT id, token_hash, client_row_id, application_id, user_id, scopes,
		        issued_at, expires_at, revoked_at, replaced_by_id
		 FROM oauth_refresh_tokens WHERE token_hash = ? LIMIT 1`,
		hash,
	)
	rt, err := scanRefresh(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, entity.ErrRefreshNotFound
		}
		return nil, err
	}
	if rt.IsRevoked() && rt.ReplacedByID != "" {
		return rt, entity.ErrReplayDetected
	}
	if rt.IsRevoked() {
		return nil, entity.ErrRefreshNotFound
	}
	if expiry, err := time.Parse(time.RFC3339Nano, rt.ExpiresAt); err == nil {
		if r.Now().After(expiry) {
			return nil, entity.ErrRefreshNotFound
		}
	}
	return rt, nil
}

// Rotate replaces the old token with a new one. Both happen in one
// transaction, and only the first caller gets a new token: everybody
// else who uses the same old token gets ErrReplayDetected.
func (r *RefreshRepo) Rotate(ctx context.Context, old *entity.RefreshToken, scopes []string, ttl time.Duration) (string, *entity.RefreshToken, error) {
	raw, rt, err := r.newRefreshToken(old.ClientRowID, old.ApplicationID, old.UserID, scopes, ttl)
	if err != nil {
		return "", nil, err
	}
	tokenDB, err := r.tokenDBByID(ctx, old.ID)
	if err != nil {
		return "", nil, fmt.Errorf("sqlstore: rotate find db: %w", err)
	}
	tx, err := tokenDB.BeginTx(ctx, nil)
	if err != nil {
		return "", nil, fmt.Errorf("sqlstore: rotate begin: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	result, err := tx.ExecContext(ctx,
		`UPDATE oauth_refresh_tokens
		 SET revoked_at = ?, replaced_by_id = ?
		 WHERE id = ? AND revoked_at IS NULL`,
		r.Now().UTC().Format(time.RFC3339Nano), rt.ID, old.ID,
	)
	if err != nil {
		return "", nil, fmt.Errorf("sqlstore: rotate refresh: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return "", nil, fmt.Errorf("sqlstore: rotate refresh: %w", err)
	}
	if changed == 0 {
		return "", nil, entity.ErrReplayDetected
	}
	if err := insertRefresh(ctx, tx, rt); err != nil {
		return "", nil, err
	}
	if err := tx.Commit(); err != nil {
		return "", nil, fmt.Errorf("sqlstore: rotate commit: %w", err)
	}
	return raw, rt, nil
}

// UseOnce records a signed renewal token of the older login way and
// reports whether this was its first use. The row points at itself,
// so it does not count as a sign-out.
func (r *RefreshRepo) UseOnce(ctx context.Context, applicationID, userID, token string, expiresAt time.Time) (bool, error) {
	tokenDB, err := r.tokenDBByApplication(ctx, applicationID)
	if err != nil {
		return false, err
	}
	id, now := uuid.New().String(), r.Now().UTC().Format(time.RFC3339Nano)
	result, err := tokenDB.ExecContext(ctx,
		`INSERT INTO oauth_refresh_tokens
		 (id, token_hash, client_row_id, application_id, user_id, issued_at, expires_at, revoked_at, replaced_by_id)
		 VALUES (?, ?, '', ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (token_hash) DO NOTHING`,
		id, tokenid.Hash(token), applicationID, userID, now, expiresAt.UTC().Format(time.RFC3339Nano), now, id,
	)
	if err != nil {
		return false, fmt.Errorf("sqlstore: record used token: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("sqlstore: record used token: %w", err)
	}
	return changed == 1, nil
}

// SignedOutSince reports whether a refresh token of the user was
// ended at or after the given time without getting a successor,
// which happens on sign-out and after a stolen token was used.
func (r *RefreshRepo) SignedOutSince(ctx context.Context, organizationID, userID string, since time.Time) (bool, error) {
	tokenDB := r.mainDB
	if r.resolve != nil {
		var err error
		if tokenDB, err = r.resolve(organizationID); err != nil {
			return false, fmt.Errorf("sqlstore: open org db %s: %w", organizationID, err)
		}
	}
	var signedOut bool
	// Without zone and fraction, so that the text comparison also
	// finds a sign-out in the same second.
	if err := tokenDB.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM oauth_refresh_tokens
		 WHERE user_id = ? AND replaced_by_id IS NULL AND revoked_at >= ?)`,
		userID, since.UTC().Format("2006-01-02T15:04:05"),
	).Scan(&signedOut); err != nil {
		return false, fmt.Errorf("sqlstore: look for sign-out: %w", err)
	}
	return signedOut, nil
}

// Revoke marks a refresh token consumed without issuing a
// replacement. Used by /oauth/revoke. Caller-supplied raw value
// → hash lookup; missing rows are tolerated (idempotent).
func (r *RefreshRepo) Revoke(ctx context.Context, raw string) error {
	hash := tokenid.Hash(raw)
	now := r.Now().UTC().Format(time.RFC3339Nano)

	tokenDB, err := r.tokenDBByHash(ctx, hash)
	if err != nil {
		if errors.Is(err, entity.ErrRefreshNotFound) {
			return nil // idempotent
		}
		return fmt.Errorf("sqlstore: revoke find db: %w", err)
	}

	_, err = tokenDB.ExecContext(ctx,
		`UPDATE oauth_refresh_tokens SET revoked_at = ?
		 WHERE token_hash = ? AND revoked_at IS NULL`,
		now, hash,
	)
	if err != nil {
		return fmt.Errorf("sqlstore: revoke refresh: %w", err)
	}
	return nil
}

// RevokeFamily ends the given token and every token that came after
// it. Used after a replay: nobody knows who holds the newest token.
// The tokens before it have been used already.
func (r *RefreshRepo) RevokeFamily(ctx context.Context, anyMemberID string) error {
	tokenDB, err := r.tokenDBByID(ctx, anyMemberID)
	if err != nil {
		if errors.Is(err, entity.ErrRefreshNotFound) {
			return nil // idempotent
		}
		return fmt.Errorf("sqlstore: revoke family find db: %w", err)
	}
	if _, err := tokenDB.ExecContext(ctx,
		`WITH RECURSIVE family (id) AS (
		   SELECT ?
		   UNION
		   SELECT t.replaced_by_id FROM oauth_refresh_tokens t
		   JOIN family f ON t.id = f.id
		   WHERE t.replaced_by_id IS NOT NULL
		 )
		 UPDATE oauth_refresh_tokens SET revoked_at = ?
		 WHERE revoked_at IS NULL AND id IN (SELECT id FROM family)`,
		anyMemberID, r.Now().UTC().Format(time.RFC3339Nano),
	); err != nil {
		return fmt.Errorf("sqlstore: revoke family: %w", err)
	}
	return nil
}

// -- internal routing helpers -----------------------------------------

// tokenDBByApplication returns the DB for the tokens of an application.
func (r *RefreshRepo) tokenDBByApplication(ctx context.Context, applicationID string) (*sql.DB, error) {
	if r.resolve == nil {
		return r.mainDB, nil
	}
	var orgID string
	var err error
	if r.appResolve != nil {
		orgID, err = r.appResolve(applicationID)
	} else {
		err = r.mainDB.QueryRowContext(ctx,
			`SELECT org_id FROM application_org_index WHERE application_id = ? LIMIT 1`,
			applicationID,
		).Scan(&orgID)
	}
	if err != nil {
		return nil, fmt.Errorf("sqlstore: lookup org for app %s: %w", applicationID, err)
	}
	orgDB, err := r.resolve(orgID)
	if err != nil {
		return nil, fmt.Errorf("sqlstore: open org db %s: %w", orgID, err)
	}
	return orgDB, nil
}

// tokenDBByHash returns the DB that owns the token with the given hash.
// In single-DB mode it returns mainDB. In multi-DB mode it scans all
// known per-org oauth DBs.
func (r *RefreshRepo) tokenDBByHash(ctx context.Context, hash string) (*sql.DB, error) {
	if r.resolve == nil {
		return r.mainDB, nil
	}
	if r.knownOrgIDs != nil {
		for _, orgID := range r.knownOrgIDs() {
			db, err := r.resolve(orgID)
			if err != nil || db == nil {
				continue
			}
			var found string
			if db.QueryRowContext(ctx,
				`SELECT token_hash FROM oauth_refresh_tokens WHERE token_hash = ? LIMIT 1`, hash,
			).Scan(&found) == nil {
				return db, nil
			}
		}
	}
	return nil, entity.ErrRefreshNotFound
}

// tokenDBByID finds the org DB that holds a refresh token with the
// given ID by scanning all known per-org oauth DBs.
//
// In single-DB mode returns mainDB immediately.
func (r *RefreshRepo) tokenDBByID(ctx context.Context, id string) (*sql.DB, error) {
	if r.resolve == nil {
		return r.mainDB, nil
	}

	var orgIDs []string
	if r.knownOrgIDs != nil {
		orgIDs = r.knownOrgIDs()
	}

	for _, orgID := range orgIDs {
		db, err := r.resolve(orgID)
		if err != nil {
			continue
		}
		var found int
		if err := db.QueryRowContext(ctx,
			`SELECT 1 FROM oauth_refresh_tokens WHERE id = ? LIMIT 1`, id,
		).Scan(&found); err == nil && found == 1 {
			return db, nil
		}
	}
	return nil, entity.ErrRefreshNotFound
}

func scanRefresh(row rowScanner) (*entity.RefreshToken, error) {
	var (
		rt          entity.RefreshToken
		scopesRaw   string
		revokedRaw  sql.NullString
		replacedRaw sql.NullString
	)
	err := row.Scan(
		&rt.ID, &rt.TokenHash, &rt.ClientRowID, &rt.ApplicationID, &rt.UserID,
		&scopesRaw, &rt.IssuedAt, &rt.ExpiresAt, &revokedRaw, &replacedRaw,
	)
	if err != nil {
		return nil, err
	}
	if scopesRaw != "" {
		_ = json.Unmarshal([]byte(scopesRaw), &rt.Scopes)
	}
	if revokedRaw.Valid {
		rt.RevokedAt = revokedRaw.String
	}
	if replacedRaw.Valid {
		rt.ReplacedByID = replacedRaw.String
	}
	return &rt, nil
}

var _ oauthserver.RefreshStore = (*RefreshRepo)(nil)
