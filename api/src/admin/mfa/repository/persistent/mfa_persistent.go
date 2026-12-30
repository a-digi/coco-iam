// Package persistent is the write half of the admin MFA repository —
// main DB, admin_user_mfa + admin_user_mfa_recovery_codes tables.
package persistent

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// ErrAlreadyEnabled signals that MFA is enabled and must be disabled before
// a new enrollment.
var ErrAlreadyEnabled = errors.New("admin-mfa: already enabled")

type AdminMfaPersistentRepo struct {
	db *sql.DB
}

func NewAdminMfaPersistentRepo(db *sql.DB) *AdminMfaPersistentRepo {
	return &AdminMfaPersistentRepo{db: db}
}

// UpsertPendingSecret writes a freshly-generated secret for /enroll,
// replacing any prior pending secret. It returns ErrAlreadyEnabled while
// MFA is enabled, because a new enrollment would switch the second factor
// off without the password.
func (r *AdminMfaPersistentRepo) UpsertPendingSecret(adminUserID, secretEnc string) error {
	res, err := r.db.Exec(
		`INSERT INTO admin_user_mfa
		   (admin_user_id, secret_enc, is_enabled, enrolled_at, confirmed_at, failed_attempts, locked_until, updated_at)
		 VALUES (?, ?, FALSE, CURRENT_TIMESTAMP, NULL, 0, NULL, CURRENT_TIMESTAMP)
		 ON CONFLICT(admin_user_id) DO UPDATE SET
		   secret_enc = excluded.secret_enc,
		   is_enabled = FALSE,
		   enrolled_at = CURRENT_TIMESTAMP,
		   confirmed_at = NULL,
		   failed_attempts = 0,
		   locked_until = NULL,
		   last_used_step = 0,
		   updated_at = CURRENT_TIMESTAMP
		 WHERE admin_user_mfa.is_enabled = FALSE`,
		adminUserID, secretEnc,
	)
	if err != nil {
		return fmt.Errorf("admin-mfa: upsert pending secret: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("admin-mfa: upsert pending secret: rows affected: %w", err)
	} else if n == 0 {
		return ErrAlreadyEnabled
	}
	return nil
}

// Confirm marks enrollment complete after a valid code was presented
// to /confirm. The code belongs to secretEnc and to the time step step, and
// cannot be used again.
func (r *AdminMfaPersistentRepo) Confirm(adminUserID, secretEnc string, step int64) error {
	res, err := r.db.Exec(
		`UPDATE admin_user_mfa
		    SET is_enabled = TRUE, last_used_step = ?, confirmed_at = CURRENT_TIMESTAMP, updated_at = CURRENT_TIMESTAMP
		  WHERE admin_user_id = ? AND secret_enc = ? AND is_enabled = FALSE`,
		step, adminUserID, secretEnc,
	)
	if err != nil {
		return fmt.Errorf("admin-mfa: confirm: %w", err)
	}
	return requireRowAffected(res, "confirm")
}

// Disable removes MFA entirely for this admin — the row and every
// recovery code are deleted, not just flagged inactive, so a
// subsequent re-enroll starts completely fresh rather than reviving
// a disabled secret.
func (r *AdminMfaPersistentRepo) Disable(adminUserID string) error {
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("admin-mfa: disable: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM admin_user_mfa_recovery_codes WHERE admin_user_id = ?`, adminUserID); err != nil {
		return fmt.Errorf("admin-mfa: disable: delete recovery codes: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM admin_user_mfa WHERE admin_user_id = ?`, adminUserID); err != nil {
		return fmt.Errorf("admin-mfa: disable: delete mfa row: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("admin-mfa: disable: commit: %w", err)
	}
	return nil
}

// CountAttempt counts one attempt before the code is checked, and locks the
// account at maxAttempts until lockUntil. It returns false if the account is
// locked. Check and count are one statement, so many attempts at the same
// time cannot get past the limit.
func (r *AdminMfaPersistentRepo) CountAttempt(adminUserID string, maxAttempts int, now, lockUntil time.Time) (bool, error) {
	const format = "2006-01-02 15:04:05"
	res, err := r.db.Exec(
		`UPDATE admin_user_mfa
		    SET failed_attempts = failed_attempts + 1,
		        locked_until = CASE WHEN failed_attempts + 1 >= ? THEN ? ELSE locked_until END,
		        updated_at = CURRENT_TIMESTAMP
		  WHERE admin_user_id = ? AND is_enabled = TRUE AND (locked_until IS NULL OR locked_until <= ?)`,
		maxAttempts, lockUntil.UTC().Format(format), adminUserID, now.UTC().Format(format),
	)
	if err != nil {
		return false, fmt.Errorf("admin-mfa: count attempt: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("admin-mfa: count attempt: rows affected: %w", err)
	}
	return n > 0, nil
}

// UseStep marks the code of the time step as used. It returns false if this
// code or a newer one was used before.
func (r *AdminMfaPersistentRepo) UseStep(adminUserID string, step int64) (bool, error) {
	res, err := r.db.Exec(
		`UPDATE admin_user_mfa SET last_used_step = ? WHERE admin_user_id = ? AND last_used_step < ?`,
		step, adminUserID, step,
	)
	if err != nil {
		return false, fmt.Errorf("admin-mfa: use step: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("admin-mfa: use step: rows affected: %w", err)
	}
	return n > 0, nil
}

// ResetFailedAttempts clears the failure counter and any lockout —
// called after a successful code verification.
func (r *AdminMfaPersistentRepo) ResetFailedAttempts(adminUserID string) error {
	_, err := r.db.Exec(
		`UPDATE admin_user_mfa
		    SET failed_attempts = 0, locked_until = NULL, updated_at = CURRENT_TIMESTAMP
		  WHERE admin_user_id = ?`,
		adminUserID,
	)
	if err != nil {
		return fmt.Errorf("admin-mfa: reset failed attempts: %w", err)
	}
	return nil
}

// ReplaceRecoveryCodes deletes every existing recovery code for this
// admin and inserts the given set of (already-hashed) replacements —
// used by /confirm (first issuance) and the regenerate endpoint
// (invalidates everything previously issued).
func (r *AdminMfaPersistentRepo) ReplaceRecoveryCodes(adminUserID string, ids, codeHashes []string) error {
	if len(ids) != len(codeHashes) {
		return fmt.Errorf("admin-mfa: replace recovery codes: ids/hashes length mismatch")
	}
	tx, err := r.db.Begin()
	if err != nil {
		return fmt.Errorf("admin-mfa: replace recovery codes: begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.Exec(`DELETE FROM admin_user_mfa_recovery_codes WHERE admin_user_id = ?`, adminUserID); err != nil {
		return fmt.Errorf("admin-mfa: replace recovery codes: delete existing: %w", err)
	}
	for i := range ids {
		if _, err := tx.Exec(
			`INSERT INTO admin_user_mfa_recovery_codes (id, admin_user_id, code_hash) VALUES (?, ?, ?)`,
			ids[i], adminUserID, codeHashes[i],
		); err != nil {
			return fmt.Errorf("admin-mfa: replace recovery codes: insert: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("admin-mfa: replace recovery codes: commit: %w", err)
	}
	return nil
}

// MarkRecoveryCodeUsed consumes a single recovery code so it can
// never be replayed.
func (r *AdminMfaPersistentRepo) MarkRecoveryCodeUsed(id string) error {
	res, err := r.db.Exec(
		`UPDATE admin_user_mfa_recovery_codes SET used_at = CURRENT_TIMESTAMP WHERE id = ? AND used_at IS NULL`,
		id,
	)
	if err != nil {
		return fmt.Errorf("admin-mfa: mark recovery code used: %w", err)
	}
	return requireRowAffected(res, "mark recovery code used")
}

func requireRowAffected(res sql.Result, op string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("admin-mfa: %s: rows affected: %w", op, err)
	}
	if n == 0 {
		return fmt.Errorf("admin-mfa: %s: no matching row", op)
	}
	return nil
}
