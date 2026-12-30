package archiver

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestSweep_KeepsUsedRefreshTokensUntilTheyExpire(t *testing.T) {
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	if err := ensureArchiveSchema(db); err != nil {
		t.Fatalf("schema: %v", err)
	}
	now := time.Now().UTC()
	for id, expires := range map[string]time.Time{"used": now.Add(time.Hour), "expired": now.Add(-time.Hour)} {
		if _, err := db.Exec(`INSERT INTO oauth_refresh_tokens
			(id, token_hash, client_row_id, application_id, user_id, scopes, issued_at, expires_at, revoked_at, replaced_by_id)
			VALUES (?, ?, 'c', 'app', 'u', '[]', ?, ?, ?, 'next')`,
			id, id, now.Format(time.RFC3339Nano), expires.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano)); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	if err := (&Archiver{baseDir: t.TempDir()}).sweepOrg(db, "org", now); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	var left string
	if err := db.QueryRow(`SELECT group_concat(id) FROM oauth_refresh_tokens`).Scan(&left); err != nil || left != "used" {
		t.Errorf("want only the used token left, got %q, %v", left, err)
	}
}
