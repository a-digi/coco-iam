package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/a-digi/coco-iam/src/oauthserver/entity"

	_ "github.com/mattn/go-sqlite3"
)

func openRefreshDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	createRefreshTable(t, db)
	return db
}

func createRefreshTable(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.Exec(`
		CREATE TABLE oauth_refresh_tokens (
		    id              TEXT PRIMARY KEY,
		    token_hash      TEXT NOT NULL UNIQUE,
		    client_row_id   TEXT NOT NULL,
		    application_id  TEXT NOT NULL,
		    user_id         TEXT NOT NULL,
		    scopes          TEXT NOT NULL DEFAULT '[]',
		    issued_at       DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
		    expires_at      DATETIME NOT NULL,
		    revoked_at      DATETIME,
		    replaced_by_id  TEXT
		);
	`); err != nil {
		t.Fatalf("schema: %v", err)
	}
}

func TestRefreshRepo_MintAndFindUnconsumed(t *testing.T) {
	r := NewRefreshRepo(openRefreshDB(t))
	raw, rec, err := r.Mint(context.Background(), "client-1", "app-1", "user-1", []string{"openid", "email"}, time.Hour)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	if raw == "" || rec.ID == "" {
		t.Fatal("Mint must return raw + record")
	}
	got, err := r.FindUnconsumed(context.Background(), raw)
	if err != nil {
		t.Fatalf("FindUnconsumed: %v", err)
	}
	if got.UserID != "user-1" || len(got.Scopes) != 2 {
		t.Errorf("unexpected record: %+v", got)
	}
}

func TestRefreshRepo_FindUnconsumed_MissReturnsSentinel(t *testing.T) {
	r := NewRefreshRepo(openRefreshDB(t))
	_, err := r.FindUnconsumed(context.Background(), "no-such-token")
	if !errors.Is(err, entity.ErrRefreshNotFound) {
		t.Errorf("want ErrRefreshNotFound, got %v", err)
	}
}

func TestRefreshRepo_RotateMarksOldConsumedLinkedToNew(t *testing.T) {
	r := NewRefreshRepo(openRefreshDB(t))
	raw1, rec1, _ := r.Mint(context.Background(), "client-1", "app-1", "user-1", []string{"openid"}, time.Hour)
	raw2, rec2, err := r.Rotate(context.Background(), rec1, []string{"openid"}, time.Hour)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if got, err := r.FindUnconsumed(context.Background(), raw2); err != nil || got.ID != rec2.ID {
		t.Errorf("new token: got %+v, %v", got, err)
	}
	// Old token raw should no longer find as unconsumed AND
	// the record carries replaced_by_id, signalling replay.
	old, err := r.FindUnconsumed(context.Background(), raw1)
	if !errors.Is(err, entity.ErrReplayDetected) {
		t.Fatalf("want ErrReplayDetected on old token reuse, got %v", err)
	}
	if old == nil || old.ID != rec1.ID || old.ReplacedByID != rec2.ID {
		t.Errorf("a replay must come with the row, got %+v", old)
	}
}

func TestRefreshRepo_RevokeMakesTokenInactive(t *testing.T) {
	r := NewRefreshRepo(openRefreshDB(t))
	raw, _, _ := r.Mint(context.Background(), "client-1", "app-1", "user-1", []string{"openid"}, time.Hour)
	if err := r.Revoke(context.Background(), raw); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	_, err := r.FindUnconsumed(context.Background(), raw)
	if !errors.Is(err, entity.ErrRefreshNotFound) {
		t.Errorf("revoked token should be missing, got %v", err)
	}
}

func TestRefreshRepo_RevokeIsIdempotent(t *testing.T) {
	r := NewRefreshRepo(openRefreshDB(t))
	if err := r.Revoke(context.Background(), "no-such-token"); err != nil {
		t.Errorf("revoke on absent should be no-op, got %v", err)
	}
}

func TestRefreshRepo_ExpiredTokenIsMissing(t *testing.T) {
	r := NewRefreshRepo(openRefreshDB(t))
	now := time.Date(2026, 4, 24, 12, 0, 0, 0, time.UTC)
	r.Now = func() time.Time { return now }

	raw, _, _ := r.Mint(context.Background(), "client-1", "app-1", "user-1", []string{"openid"}, time.Hour)
	now = now.Add(2 * time.Hour) // jump past expiry

	_, err := r.FindUnconsumed(context.Background(), raw)
	if !errors.Is(err, entity.ErrRefreshNotFound) {
		t.Errorf("expired token should be missing, got %v", err)
	}
}

func TestRefreshRepo_RevokeFamilyEndsTheNewestToken(t *testing.T) {
	// 300 renewals: a session of a few days, renewed every 15 minutes.
	r := NewRefreshRepo(openRefreshDB(t))
	ctx := context.Background()
	_, first, _ := r.Mint(ctx, "c", "app", "u", []string{"openid"}, time.Hour)
	other, _, _ := r.Mint(ctx, "c", "app", "u", []string{"openid"}, time.Hour)
	newest, current := "", first
	for range 300 {
		var err error
		if newest, current, err = r.Rotate(ctx, current, []string{"openid"}, time.Hour); err != nil {
			t.Fatalf("Rotate: %v", err)
		}
	}
	if err := r.RevokeFamily(ctx, first.ID); err != nil {
		t.Fatalf("RevokeFamily: %v", err)
	}
	if _, err := r.FindUnconsumed(ctx, newest); !errors.Is(err, entity.ErrRefreshNotFound) {
		t.Errorf("the newest token must be ended, got %v", err)
	}
	if _, err := r.FindUnconsumed(ctx, other); err != nil {
		t.Errorf("another session must stay, got %v", err)
	}
}

func TestRefreshRepo_RotateAtTheSameMomentGivesOneToken(t *testing.T) {
	r := NewRefreshRepo(openRefreshFile(t))
	_, old, err := r.Mint(context.Background(), "c", "app", "u", []string{"openid"}, time.Hour)
	if err != nil {
		t.Fatalf("Mint: %v", err)
	}
	results := make(chan error, 10)
	for range cap(results) {
		go func() {
			_, _, err := r.Rotate(context.Background(), old, []string{"openid"}, time.Hour)
			results <- err
		}()
	}
	given := 0
	for range cap(results) {
		switch err := <-results; {
		case err == nil:
			given++
		case !errors.Is(err, entity.ErrReplayDetected):
			t.Errorf("want ErrReplayDetected, got %v", err)
		}
	}
	if given != 1 {
		t.Errorf("want 1 new token, got %d", given)
	}
}

func TestRefreshRepo_UseOnce(t *testing.T) {
	r := NewRefreshRepo(openRefreshDB(t))
	ctx, end := context.Background(), time.Now().Add(time.Hour)
	for i, want := range []bool{true, false, false} {
		if first, err := r.UseOnce(ctx, "app", "u", "signed-token", end); err != nil || first != want {
			t.Errorf("use %d: got %v, %v", i+1, first, err)
		}
	}
	if first, err := r.UseOnce(ctx, "app", "u", "other-token", end); err != nil || !first {
		t.Errorf("other token: got %v, %v", first, err)
	}
	if out, err := r.SignedOutSince(ctx, "org", "u", time.Now().Add(-time.Hour)); err != nil || out {
		t.Errorf("a used token is no sign-out: got %v, %v", out, err)
	}
}

func TestRefreshRepo_SignedOutSince(t *testing.T) {
	r := NewRefreshRepo(openRefreshDB(t))
	ctx := context.Background()
	start := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	now := start
	r.Now = func() time.Time { return now }
	check := func(when, user string, since time.Time, want bool) {
		t.Helper()
		if got, err := r.SignedOutSince(ctx, "org", user, since); err != nil || got != want {
			t.Errorf("%s: got %v, %v", when, got, err)
		}
	}
	_, old, _ := r.Mint(ctx, "c", "app", "u", []string{"openid"}, time.Hour)
	now = start.Add(time.Minute)
	raw, _, err := r.Rotate(ctx, old, []string{"openid"}, time.Hour)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	check("after a renewal", "u", start, false)
	now = start.Add(2*time.Minute + 300*time.Millisecond)
	if err := r.Revoke(ctx, raw); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	check("session from before the sign-out", "u", start, true)
	check("session from the same second", "u", start.Add(2*time.Minute), true)
	check("session from after the sign-out", "u", start.Add(3*time.Minute), false)
	check("another person", "other", start, false)
}

// openRefreshFile returns a database with several connections, which
// the database in memory cannot have.
func openRefreshFile(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	createRefreshTable(t, db)
	return db
}
