package persistent_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/a-digi/coco-iam/src/applications/mail/repository/persistent"
	"github.com/a-digi/coco-iam/src/applications/mail/repository/query"
	"github.com/a-digi/coco-orm/orm"
)

func TestSMTPPasswordIsEncryptedInTheDatabase(t *testing.T) {
	mgr, err := orm.NewDatabaseManager("org.db", t.TempDir(), []string{filepath.Join("..", "..", "..", "..", "..", "config", "db", "org_user_migrations")})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SyncMigrations(); err != nil {
		t.Fatal(err)
	}
	db := mgr.Connector.DB
	t.Cleanup(func() { db.Close() })
	write, read := persistent.NewAppMailAccountsPersistentRepo(db, "app"), query.NewAppMailAccountsQueryRepo(db, "app")
	account := persistent.AppMailAccountWrite{Name: "main", Host: "mail.test", Port: 587, Username: "u", Password: "first-password", FromEmail: "a@b.test"}
	id, err := write.Create(account)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		var stored string
		if err := db.QueryRow(`SELECT password FROM app_mail_smtp_accounts WHERE id = ?`, id).Scan(&stored); err != nil || strings.Contains(stored, want) {
			t.Errorf("password is readable in the database: %q %v", stored, err)
		}
		if got, err := read.Get(id); err != nil || got.Password != want {
			t.Errorf("want %q, got %v %v", want, got, err)
		}
	}
	check("first-password")
	account.ID, account.Password = id, "second-password"
	if err := write.Update(account); err != nil {
		t.Fatal(err)
	}
	check("second-password")

	if _, err := db.Exec(`UPDATE app_mail_smtp_accounts SET password = 'from an older version'`); err != nil {
		t.Fatal(err)
	}
	if got, err := read.Get(id); err != nil || got.Password != "from an older version" {
		t.Errorf("a clear text password of an older version must still work: %v %v", got, err)
	}
}
