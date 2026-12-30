package acl_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/a-digi/coco-iam/config/di"
	"github.com/a-digi/coco-iam/config/resource"
	"github.com/a-digi/coco-oauth/oauth"
	"github.com/a-digi/coco-orm/orm"
	"github.com/a-digi/coco-server/server/request"
)

type noLog struct{}

func (noLog) Info(string, ...interface{})    {}
func (noLog) Warning(string, ...interface{}) {}
func (noLog) Error(string, ...interface{})   {}
func (noLog) Close()                         {}

// "low" may assign roles and has "organizations:read". Everybody in the
// group "root" is super admin.
func adminDB(t *testing.T) *orm.DatabaseManager {
	t.Helper()
	manager, err := orm.NewDatabaseManager("main.db", t.TempDir(), nil)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { manager.Connector.DB.Close() })
	if _, err := manager.Connector.DB.Exec(`
		CREATE TABLE admin_users (id TEXT, username TEXT, email TEXT, created_at DATETIME, is_super_admin BOOLEAN, is_active BOOLEAN);
		CREATE TABLE admin_groups (id TEXT, title TEXT, group_description TEXT, created_at DATETIME, is_active BOOLEAN);
		CREATE TABLE admin_acl (id TEXT PRIMARY KEY, user_id TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, roles JSON, is_active BOOLEAN);
		CREATE TABLE admin_group_acl (id TEXT PRIMARY KEY, group_id TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, roles JSON, is_active BOOLEAN);
		CREATE TABLE admin_group_members (id TEXT PRIMARY KEY, group_id TEXT, user_id TEXT, created_at DATETIME DEFAULT CURRENT_TIMESTAMP, is_active BOOLEAN);
		INSERT INTO admin_users VALUES ('boss', 'boss', 'b@x.test', '2026-01-01', TRUE, TRUE), ('low', 'low', 'l@x.test', '2026-01-01', FALSE, TRUE), ('new', 'new', 'n@x.test', '2026-01-01', FALSE, TRUE);
		INSERT INTO admin_groups VALUES ('root', 'root', '', '2026-01-01', TRUE), ('readers', 'readers', '', '2026-01-01', TRUE);
		INSERT INTO admin_acl (id, user_id, roles, is_active) VALUES
			('acl-low', 'low', '["organizations:read","admin:users:acl:write"]', TRUE),
			('acl-off', 'new', '["super:admin"]', FALSE);
		INSERT INTO admin_group_acl (id, group_id, roles, is_active) VALUES
			('acl-root', 'root', '["super:admin"]', TRUE), ('acl-readers', 'readers', '["organizations:read"]', TRUE);
		INSERT INTO admin_group_members (id, group_id, user_id, is_active) VALUES ('m1', 'readers', 'low', TRUE), ('m2', 'root', 'new', FALSE)`); err != nil {
		t.Fatalf("schema: %v", err)
	}
	return manager
}

func TestOnlyRolesOfTheCallerCanBeGranted(t *testing.T) {
	for _, tc := range []struct{ name, method, address, body string }{
		{"super admin to oneself", "POST", "{res:admin_acl}", `{"user_id":"low","roles":["super:admin"]}`},
		{"super admin in the own entry", "PATCH", "{res:admin_acl}/{id:acl-low}", `{"roles":["super:admin"]}`},
		{"same with put", "PUT", "{res:admin_acl}/{id:acl-low}", `{"roles":["super:admin"]}`},
		{"another role one does not have", "POST", "{res:admin_acl}", `{"user_id":"low","roles":["applications:write"]}`},
		{"switch on an entry with super admin", "PATCH", "{res:admin_acl}/{id:acl-off}", `{"is_active":true}`},
		{"same with post", "POST", "{res:admin_acl}", `{"user_id":"new","roles":["super:admin"]}`},
		{"super admin to the own group", "POST", "{res:admin_group_acl}", `{"group_id":"readers","roles":["super:admin"]}`},
		{"same with patch", "PATCH", "{res:admin_group_acl}/{id:acl-readers}", `{"roles":["super:admin"]}`},
		{"join a group of super admins", "POST", "{res:admin_group_members}", `{"group_id":"root","user_id":"low","is_active":true}`},
		{"same with other spelling", "POST", "{res:admin_group_members}", `{"GROUP_ID":"root","user_id":"low","is_active":true}`},
		{"move the membership there", "PATCH", "{res:admin_group_members}/{id:m1}", `{"group_id":"root"}`},
		{"take over a membership there", "PATCH", "{res:admin_group_members}/{id:m2}", `{"user_id":"low","is_active":true}`},
		{"same with put", "PUT", "{res:admin_group_members}/{id:m2}", `{"id":"m2","group_id":"root","user_id":"low","created_at":"","is_active":true}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manager := adminDB(t)
			if code, body := call(t, manager, "low", tc.method, tc.address, tc.body); code != http.StatusForbidden {
				t.Errorf("low: want 403, got %d %s", code, body)
			}
			if code, body := call(t, manager, "boss", tc.method, tc.address, tc.body); code != http.StatusOK && code != http.StatusCreated {
				t.Errorf("super admin: want success, got %d %s", code, body)
			}
		})
	}
}

func TestRolesOfTheCallerCanBeGranted(t *testing.T) {
	for _, tc := range []struct{ name, method, address, body string }{
		{"role one has", "POST", "{res:admin_acl}", `{"user_id":"new","roles":["organizations:read"]}`},
		{"take a role away", "PATCH", "{res:admin_acl}/{id:acl-low}", `{"roles":["organizations:read"]}`},
		{"group with roles one has", "POST", "{res:admin_group_members}", `{"id":"m3","group_id":"readers","user_id":"new","is_active":true}`},
		{"end a membership", "DELETE", "{res:admin_group_members}/{id:m1}", ""},
		{"list memberships", "GET", "{res:admin_group_members}", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if code, body := call(t, adminDB(t), "low", tc.method, tc.address, tc.body); code != http.StatusOK && code != http.StatusCreated {
				t.Errorf("want success, got %d %s", code, body)
			}
		})
	}
}

func TestALostRoleInTheTokenGrantsNothing(t *testing.T) {
	manager := adminDB(t)
	if _, err := manager.Connector.DB.Exec(`UPDATE admin_users SET is_super_admin = FALSE WHERE id = 'boss'`); err != nil {
		t.Fatal(err)
	}
	if code, body := call(t, manager, "boss", "POST", "{res:admin_acl}", `{"user_id":"boss","roles":["super:admin"]}`); code != http.StatusForbidden {
		t.Errorf("want 403, got %d %s", code, body)
	}
}

func call(t *testing.T, manager *orm.DatabaseManager, caller, method, address, body string) (int, string) {
	t.Helper()
	token, _, err := oauth.SignHS256([]byte("secret-only-for-this-test-secret"), "test", "test", caller, []string{"super:admin"}, time.Minute)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	r := httptest.NewRequest(method, "/", strings.NewReader(body))
	r.URL.Path = "/api/v1/admin/" + address
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	resource.GetApiResourceHandler().ServeHTTP(request.NewContext(w, r, di.NewContextBag(manager, noLog{})))
	return w.Code, w.Body.String()
}
