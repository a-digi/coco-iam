package authentication

import (
	"database/sql"
	"fmt"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestLimitsOfTheScopesAreNeverLost(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE application_scopes (application_id TEXT, scope_id TEXT, resource_ids TEXT, is_active BOOLEAN);
		INSERT INTO application_scopes VALUES ('app', 'free', NULL, TRUE), ('app', 'limited', '["one"]', TRUE), ('app', 'broken', '["one"', TRUE), ('other', 'free', '["two"]', TRUE)`); err != nil {
		t.Fatal(err)
	}
	got, err := loadScopeResourceIDs(db, "app", []string{"free", "limited", "broken"})
	if err == nil {
		t.Errorf("an unreadable limit must stop the sign-in, got %v", got)
	}
	if _, err := db.Exec(`DELETE FROM application_scopes WHERE scope_id = 'broken'`); err != nil {
		t.Fatal(err)
	}
	if got, err := loadScopeResourceIDs(db, "app", []string{"free", "limited", "broken"}); err != nil || len(got) != 1 || fmt.Sprint(got["limited"]) != "[one]" {
		t.Errorf("want only the id one, got %v %v", got, err)
	}
	db.Close()
	if _, err := loadScopeResourceIDs(db, "app", []string{"free", "limited", "broken"}); err == nil {
		t.Error("a database error must not mean no limit")
	}
}
