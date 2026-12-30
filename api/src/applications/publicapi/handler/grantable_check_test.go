package handler

import (
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/a-digi/coco-iam/config/di"
	"github.com/a-digi/coco-iam/src/applications/publicapi/auth"
	"github.com/a-digi/coco-orm/orm"
	"github.com/a-digi/coco-server/server/request"
)

func TestCallerGetsNoRolesThroughOtherUsersOrGroups(t *testing.T) {
	mgr, err := orm.NewDatabaseManager("org.db", t.TempDir(), []string{filepath.Join("..", "..", "..", "..", "config", "db", "org_user_migrations")})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.SyncMigrations(); err != nil {
		t.Fatal(err)
	}
	db := mgr.Connector.DB
	t.Cleanup(func() { db.Close() })
	caller := &auth.Caller{ApplicationID: "app", UserID: "caller", OrganizationID: "org", Grantable: []string{"read"}, OrgDB: db}
	ctx := func() (request.RequestContext, *httptest.ResponseRecorder) {
		w := httptest.NewRecorder()
		return request.NewContext(w, httptest.NewRequest("POST", "/", nil), di.NewContextBag(mgr, nil)), w
	}
	for i, tc := range []struct {
		name, setup string
		group       bool
		want        int
	}{
		{"user without roles", ``, false, 200},
		{"user with a role the caller can grant", `INSERT INTO application_user_acl (id, application_id, user_id, roles, is_active) VALUES ('a', 'app', 'user', '["read"]', TRUE)`, false, 200},
		{"user with a higher role", `INSERT INTO application_user_acl (id, application_id, user_id, roles, is_active) VALUES ('a', 'app', 'user', '["read","admin"]', TRUE)`, false, 403},
		{"user with a role in another application", `INSERT INTO application_user_acl (id, application_id, user_id, roles, is_active) VALUES ('a', 'other', 'user', '["read"]', TRUE)`, false, 403},
		{"user with a higher organization role", `INSERT INTO organization_user_acl (id, user_id, roles, is_active) VALUES ('a', 'user', '["admin"]', TRUE)`, false, 403},
		{"user with a higher role through a group", `INSERT INTO organization_group_acl (id, group_id, roles, is_active) VALUES ('a', 'group', '["admin"]', TRUE);
			INSERT INTO user_group_members (id, group_id, user_id, is_active) VALUES ('m', 'group', 'user', TRUE)`, false, 403},
		{"user with unreadable roles", `INSERT INTO application_user_acl (id, application_id, user_id, roles, is_active) VALUES ('a', 'app', 'user', '[', TRUE)`, false, 500},
		{"group with a role the caller can grant", `INSERT INTO application_group_acl (id, application_id, group_id, roles, is_active) VALUES ('a', 'app', 'group', '["read"]', TRUE)`, true, 200},
		{"group with a higher role", `INSERT INTO application_group_acl (id, application_id, group_id, roles, is_active) VALUES ('a', 'app', 'group', '["admin"]', TRUE)`, true, 403},
		{"group with a higher organization role", `INSERT INTO organization_group_acl (id, group_id, roles, is_active) VALUES ('a', 'group', '["admin"]', TRUE)`, true, 403},
	} {
		if _, err := db.Exec(`PRAGMA foreign_keys = OFF; DELETE FROM application_user_acl; DELETE FROM organization_user_acl; DELETE FROM application_group_acl;
			DELETE FROM organization_group_acl; DELETE FROM user_group_members;` + tc.setup); err != nil {
			t.Fatalf("%d %s: %v", i, tc.name, err)
		}
		reqCtx, w := ctx()
		allowed := false
		if tc.group {
			allowed = callerMayAddToGroup(reqCtx, caller, "group")
		} else {
			allowed = callerMayChangeUser(reqCtx, caller, "user")
		}
		if allowed != (tc.want == 200) || w.Code != tc.want {
			t.Errorf("%s: want %d, got %v %d %s", tc.name, tc.want, allowed, w.Code, w.Body)
		}
	}
	if _, err := db.Exec(`INSERT INTO application_user_acl (id, application_id, user_id, roles, is_active) VALUES ('own', 'app', 'caller', '["admin"]', TRUE);
		INSERT INTO users (id, username, email) VALUES ('user', 'person', 'person@example.test')`); err != nil {
		t.Fatal(err)
	}
	if reqCtx, w := ctx(); !callerMayChangeUser(reqCtx, caller, "caller") {
		t.Errorf("the own account must be allowed: %s", w.Body)
	}
	for password, want := range map[string]bool{"a": false, "Start-Pass-123!": true} {
		if reqCtx, w := ctx(); passwordFollowsRules(reqCtx, caller, db, "user", password) != want {
			t.Errorf("password %q: want %v, got %d %s", password, want, w.Code, w.Body)
		}
	}
}
