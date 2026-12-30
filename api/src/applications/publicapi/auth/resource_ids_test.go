package auth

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
	got, err := loadResourceIDs(db, "app")
	if err != nil || len(got) != 2 || fmt.Sprint(got["limited"]) != "[one]" || got["broken"] == nil || len(got["broken"]) != 0 {
		t.Errorf("want only the id one, and no id for the unreadable limit, got %v %v", got, err)
	}
	db.Close()
	if _, err := loadResourceIDs(db, "app"); err == nil {
		t.Error("a database error must not mean no limit")
	}
}
