// Package adminaccount tests with the real routes and migrations that nobody
// gets into the account of an admin without the right to it.
package adminaccount

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a-digi/coco-iam/config"
	dbInstall "github.com/a-digi/coco-iam/config/db"
	"github.com/a-digi/coco-iam/config/di"
	"github.com/a-digi/coco-iam/config/resource"
	"github.com/a-digi/coco-iam/src/activation"
	activation_admin "github.com/a-digi/coco-iam/src/activation/admin"
	mfa "github.com/a-digi/coco-iam/src/admin/mfa/handler"
	"github.com/a-digi/coco-iam/src/admin/users"
	"github.com/a-digi/coco-iam/src/admin/users/authentication"
	"github.com/a-digi/coco-iam/src/auth/oauth/renew"
	"github.com/a-digi/coco-iam/src/userrules"
	lift_routes "github.com/a-digi/coco-lift/routes"
	"github.com/a-digi/coco-lift/security"
	"github.com/a-digi/coco-oauth/oauth"
	"github.com/a-digi/coco-orm/orm"
	"github.com/a-digi/coco-server/server/request"
	"github.com/a-digi/coco-server/server/routing"
	"github.com/pquerna/otp/totp"
	"gopkg.in/yaml.v3"
)

const (
	secret   = "secret-only-for-this-test-secret"
	password = "Start-Pass-123!"
	other    = "Other-Pass-456!"
)

// The config folder is a copy with a config.json for the tests. The
// migrations get the year first, because an empty database needs them in the
// order of their dates.
func TestMain(m *testing.M) {
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "adminaccount")
		if err != nil {
			panic(err)
		}
		defer os.RemoveAll(dir)
		if err := os.CopyFS(dir, os.DirFS("../../config")); err != nil {
			panic(err)
		}
		cfg := fmt.Sprintf(`{"auth":{"issuer":"test","audience":"test","hs256_secret":%q}}`, secret)
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
			panic(err)
		}
		dayFirst := regexp.MustCompile(`^(\d\d)_(\d\d)_(\d{4})_(.*)$`)
		files, _ := filepath.Glob(filepath.Join(dir, "db/migrations/*.sql"))
		for _, f := range files {
			if err := os.Rename(f, filepath.Join(filepath.Dir(f), dayFirst.ReplaceAllString(filepath.Base(f), "${3}_${2}_${1}_${4}"))); err != nil {
				panic(err)
			}
		}
		os.Setenv(config.EnvVarConfigDir, dir)
		return m.Run()
	}())
}

type noLog struct{}

func (noLog) Info(string, ...interface{})    {}
func (noLog) Warning(string, ...interface{}) {}
func (noLog) Error(string, ...interface{})   {}
func (noLog) Close()                         {}

type notNeeded struct{}

func (notNeeded) ServeHTTP(c request.RequestContext) { c.GetWriter().WriteHeader(299) }

type server struct {
	*testing.T
	router *routing.RouteBuilder
	db     *orm.DatabaseManager
}

func start(t *testing.T) *server {
	t.Helper()
	migrations, err := config.ExtractMigrationsToTemp()
	if err != nil {
		t.Fatal(err)
	}
	db, err := orm.NewDatabaseManager("main.db", filepath.Join(t.TempDir(), "db"), []string{migrations})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Connector.DB.Close() })
	if err := dbInstall.Install(db); err != nil {
		t.Fatal(err)
	}
	yamlBytes, _ := lift_routes.LoadRoutesYAML(config.ConfigFS)
	var routes routing.RoutesYAML
	if err := yaml.Unmarshal(yamlBytes, &routes); err != nil {
		t.Fatal(err)
	}
	handlers := map[string]routing.HandlerInterface{}
	var fill func([]routing.RouteConfig)
	fill = func(all []routing.RouteConfig) {
		for _, r := range all {
			if r.Executor != "" {
				handlers[r.Executor] = notNeeded{}
			}
			fill(r.Children)
		}
	}
	fill(routes.Routes)
	for name, h := range map[string]routing.HandlerInterface{
		"ApiResourceHandler":              resource.GetApiResourceHandler(),
		"AdminLoginHandler":               &authentication.DatabaseAuthenticationLogin{},
		"TokenRenewHandler":               &renew.TokenRenewHandler{},
		"MfaEnrollHandler":                &mfa.MfaEnrollHandler{},
		"MfaConfirmHandler":               &mfa.MfaConfirmHandler{},
		"VerifyMfaHandler":                &mfa.VerifyMfaHandler{},
		"ActivationChangePasswordHandler": &activation_admin.ChangePasswordHandler{},
		"AdminUserResetPasswordHandler":   &users.AdminUserResetPasswordHandler{},
	} {
		if handlers[name] == nil {
			t.Fatalf("no route uses %s", name)
		}
		handlers[name] = h
	}
	cfg, err := config.ReadConfigFile("config.json")
	if err != nil {
		t.Fatal(err)
	}
	ctx := di.NewContextBag(db, noLog{})
	rules := userrules.NewStore(db, nil)
	ctx.Set(userrules.ContextBagKeyStore, rules)
	ctx.Set(activation.ContextBagKeyService, activation.NewService(db.Connector.DB, nil, activation.NewAdminStore(db), nil, nil, nil, nil, rules, noLog{}))
	router := &routing.RouteBuilder{HandlerMap: handlers}
	router.AddContext(ctx)
	router.AddRoute(routing.Routes{YamlContent: yamlBytes, HandlerMap: handlers})
	router.SecurityLayer = security.NewScopeSecurityLayer(handlers, cfg, yamlBytes)
	return &server{t, router, db}
}

func (s *server) exec(query string, args ...interface{}) {
	s.Helper()
	if _, err := s.db.Connector.DB.Exec(query, args...); err != nil {
		s.Fatal(err)
	}
}

// admin creates an active admin with the password. Without superAdmin the
// admin has the roles instead.
func (s *server) admin(name string, superAdmin bool, roles ...string) string {
	s.Helper()
	if err := dbInstall.AddSuperadminWithArgs(s.db, name, name+"@example.test", password); err != nil {
		s.Fatal(err)
	}
	var id string
	if err := s.db.Connector.DB.QueryRow(`SELECT id FROM admin_users WHERE username = ?`, name).Scan(&id); err != nil {
		s.Fatal(err)
	}
	if !superAdmin {
		s.exec(`UPDATE admin_users SET is_super_admin = FALSE WHERE id = ?`, id)
		list, _ := json.Marshal(roles)
		s.exec(`INSERT INTO admin_acl (id, user_id, roles, is_active) VALUES (?, ?, ?, TRUE)`, "acl-"+name, id, string(list))
	}
	// The tokens of the tests are from now, so the password must be older.
	s.exec(`UPDATE admin_auth_password SET changed_at = '2026-01-01 00:00:00' WHERE user_id = ?`, id)
	return id
}

func token(id string, scopes ...string) string {
	t, _, err := oauth.SignHS256([]byte(secret), "test", "test", id, scopes, 30*time.Minute)
	if err != nil {
		panic(err)
	}
	return t
}

func (s *server) call(method, path, bearer, body string) (int, map[string]interface{}) {
	r := httptest.NewRequest(method, "/api/v1/"+strings.NewReplacer("{", "%7B", "}", "%7D").Replace(path), strings.NewReader(body))
	if bearer != "" {
		r.Header.Set("Authorization", "Bearer "+bearer)
	}
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	var out struct{ Message interface{} }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	message, ok := out.Message.(map[string]interface{})
	if !ok {
		message = map[string]interface{}{"text": fmt.Sprint(out.Message)}
	}
	return w.Code, message
}

func (s *server) want(code int, method, path, bearer, body string) map[string]interface{} {
	s.Helper()
	got, message := s.call(method, path, bearer, body)
	if got != code {
		s.Fatalf("%s %s: want %d, got %d %v", method, path, code, got, message)
	}
	return message
}

func signIn(name, pw string) string { return fmt.Sprintf(`{"username":%q,"password":%q}`, name, pw) }

func TestPasswordReset(t *testing.T) {
	t.Parallel()
	s := start(t)
	boss := s.admin("boss", true)
	low := s.admin("low", false, "admin:users:write")
	reader := s.admin("reader", false, "organizations:read")
	equal := s.admin("equal", false, "admin:users:write")
	reset := func(id string) string { return "admin/users/{id:" + id + "}/reset-password" }
	body := `{"new_password":"` + other + `"}`

	s.want(403, "POST", reset(boss), token(low, "admin:users:write"), body)
	s.want(403, "POST", reset(reader), token(low, "admin:users:write"), body)
	s.exec(`UPDATE admin_users SET is_active = FALSE WHERE id = ?`, boss)
	s.want(403, "POST", reset(boss), token(low, "admin:users:write"), body)
	s.exec(`UPDATE admin_users SET is_active = TRUE WHERE id = ?`, boss)
	s.want(200, "POST", "admin/oauth/authenticate", "", signIn("boss", password))

	s.want(400, "POST", reset(equal), token(low, "admin:users:write"), `{"new_password":"a"}`)
	s.want(200, "POST", reset(equal), token(low, "admin:users:write"), body)
	s.want(200, "POST", reset(low), token(boss, "super:admin"), body)
	s.want(200, "POST", "admin/oauth/authenticate", "", signIn("low", other))
}

func TestChangeOfAnAdminUser(t *testing.T) {
	t.Parallel()
	s := start(t)
	boss := s.admin("boss", true)
	low := s.admin("low", false, "admin:users:write")
	equal := s.admin("equal", false, "admin:users:write")
	user := func(id string) string { return "admin/{res:users}/{id:" + id + "}" }
	// The route asks for super:admin. This token still has it, although low is
	// no super admin any more.
	bearer := token(low, "super:admin")

	s.want(403, "DELETE", user(boss), bearer, "")
	s.want(403, "PATCH", user(boss), bearer, `{"email":"low+boss@example.test"}`)
	s.want(403, "PATCH", user(boss), bearer, `{"is_super_admin":false}`)
	for _, field := range []string{"is_super_admin", "IS_SUPER_ADMIN", "Is_Super_Admin", "i\u017f_super_admin"} {
		if code, _ := s.call("PATCH", user(low), bearer, `{"`+field+`":true}`); code < 400 {
			t.Errorf("%s: want an error, got %d", field, code)
		}
	}
	s.want(400, "PATCH", user(equal), bearer, `{"Username":"boss2"}`)
	var superAdmins int
	if err := s.db.Connector.DB.QueryRow(`SELECT COUNT(*) FROM admin_users WHERE is_super_admin = TRUE`).Scan(&superAdmins); err != nil || superAdmins != 1 {
		t.Errorf("want 1 super admin, got %d %v", superAdmins, err)
	}
	s.want(200, "PATCH", user(equal), bearer, `{"email":"new@example.test"}`)
	s.want(200, "PATCH", user(low), token(boss, "super:admin"), `{"email":"low2@example.test","is_active":true,"is_super_admin":true}`)
	s.want(200, "DELETE", user(equal), token(boss, "super:admin"), "")
}

func TestRenewal(t *testing.T) {
	t.Parallel()
	renewWith := func(s *server, bearer string) (int, map[string]interface{}) {
		return s.call("POST", "admin/oauth/renew", "", `{"refresh_token":"`+bearer+`"}`)
	}
	for _, tc := range []struct{ name, change string }{
		{"inactive", `UPDATE admin_users SET is_active = FALSE WHERE id = ?`},
		{"deleted", `DELETE FROM admin_users WHERE id = ?`},
		{"must change the password", `UPDATE admin_users SET must_change_password = TRUE WHERE id = ?`},
		{"password changed later", `UPDATE admin_auth_password SET changed_at = datetime('now', '+5 seconds') WHERE user_id = ?`},
		{"no role left", `UPDATE admin_acl SET is_active = FALSE WHERE user_id = ?`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := start(t)
			id := s.admin("low", false, "organizations:read")
			s.exec(tc.change, id)
			if code, message := renewWith(s, token(id, "organizations:read")); code != 401 {
				t.Errorf("want 401, got %d %v", code, message)
			}
		})
	}
	s := start(t)
	id := s.admin("low", false, "organizations:read")
	for _, scope := range []string{"system:mfa_required", "system:pwd_reset_required"} {
		if code, _ := renewWith(s, token(id, scope)); code != 401 {
			t.Errorf("%s: want 401, got %d", scope, code)
		}
	}
	if code, _ := renewWith(s, "nothing"); code != 401 {
		t.Errorf("invalid token: want 401, got %d", code)
	}
	code, message := renewWith(s, token(id, "super:admin"))
	if code != 200 {
		t.Fatalf("want 200, got %d %v", code, message)
	}
	validator, err := oauth.NewValidatorFromConfig(oauth.AuthConfig{Issuer: "test", Audience: "test", HS256Secret: secret})
	if err != nil {
		t.Fatal(err)
	}
	if _, scopes, _, err := validator.Validate(message["access_token"].(string)); err != nil || fmt.Sprint(scopes) != "[organizations:read]" {
		t.Errorf("want only the roles of the database, got %v %v", scopes, err)
	}
	if code, _ := renewWith(s, message["access_token"].(string)); code != 200 {
		t.Errorf("second renewal: want 200, got %d", code)
	}
}

// enrolled switches MFA on through the API and returns the TOTP secret, the
// recovery codes and the used code.
func (s *server) enrolled(id string) (string, []interface{}, string) {
	s.Helper()
	key := s.want(200, "POST", "admin/users/me/mfa/enroll", token(id, "super:admin"), "{}")["secret"].(string)
	code := codeAt(key, 0)
	message := s.want(200, "POST", "admin/users/me/mfa/confirm", token(id, "super:admin"), `{"code":"`+code+`"}`)
	return key, message["recovery_codes"].([]interface{}), code
}

func codeAt(key string, steps int) string {
	code, err := totp.GenerateCode(key, time.Now().Add(time.Duration(steps)*30*time.Second))
	if err != nil {
		panic(err)
	}
	return code
}

func TestMFACannotBeSkipped(t *testing.T) {
	t.Parallel()
	s := start(t)
	id := s.admin("boss", true)
	s.enrolled(id)
	s.want(202, "POST", "admin/oauth/authenticate", "", signIn("boss", password))

	s.exec(`UPDATE admin_users SET must_change_password = TRUE WHERE id = ?`, id)
	pending := s.want(200, "POST", "admin/oauth/authenticate", "", signIn("boss", password))["access_token"].(string)
	if got := s.want(200, "POST", "auth/change-password", pending, `{"new_password":"`+other+`"}`)["token"]; got != nil {
		t.Errorf("a new password must not replace the code, got a token")
	}
	s.want(202, "POST", "admin/oauth/authenticate", "", signIn("boss", other))

	s.want(409, "POST", "admin/users/me/mfa/enroll", token(id, "super:admin"), "{}")
	s.want(202, "POST", "admin/oauth/authenticate", "", signIn("boss", other))
}

func TestNewPasswordWithoutMFAGivesAToken(t *testing.T) {
	t.Parallel()
	s := start(t)
	id := s.admin("boss", true)
	s.exec(`UPDATE admin_users SET must_change_password = TRUE WHERE id = ?`, id)
	pending := s.want(200, "POST", "admin/oauth/authenticate", "", signIn("boss", password))["access_token"].(string)
	first, ok := s.want(200, "POST", "auth/change-password", pending, `{"new_password":"`+other+`"}`)["token"].(map[string]interface{})
	if !ok {
		t.Fatal("want a token")
	}
	s.want(200, "POST", "admin/oauth/renew", "", `{"refresh_token":"`+first["access_token"].(string)+`"}`)
}

func TestMFACodes(t *testing.T) {
	t.Parallel()
	s := start(t)
	id := s.admin("boss", true)
	key, recovery, used := s.enrolled(id)
	verify := func(code string) int {
		got, _ := s.call("POST", "admin/oauth/verify-mfa", token(id, "system:mfa_required"), `{"code":"`+code+`"}`)
		return got
	}
	if got := verify(used); got != 400 {
		t.Errorf("code of the enrollment again: want 400, got %d", got)
	}
	next := codeAt(key, 1)
	if first, second := verify(next), verify(next); first != 200 || second != 400 {
		t.Errorf("a code works once: want 200 and 400, got %d and %d", first, second)
	}
	code := url.QueryEscape(recovery[0].(string))
	if first, second := verify(code), verify(code); first != 200 || second != 400 {
		t.Errorf("a recovery code works once: want 200 and 400, got %d and %d", first, second)
	}
	s.exec(`UPDATE admin_users SET is_active = FALSE WHERE id = ?`, id)
	if got := verify(recovery[1].(string)); got != 401 {
		t.Errorf("inactive admin: want 401, got %d", got)
	}
}

func TestMFAGuessesAtTheSameTime(t *testing.T) {
	t.Parallel()
	s := start(t)
	id := s.admin("boss", true)
	_, recovery, _ := s.enrolled(id)
	const attempts = 12
	codes := make([]int, attempts)
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Go(func() {
			codes[i], _ = s.call("POST", "admin/oauth/verify-mfa", token(id, "system:mfa_required"), `{"code":"wrong"}`)
		})
	}
	wg.Wait()
	checked := 0
	for _, code := range codes {
		if code == 400 {
			checked++
		}
	}
	if checked > 5 {
		t.Errorf("want at most 5 checked guesses, got %d of %v", checked, codes)
	}
	bearer := token(id, "system:mfa_required")
	s.want(429, "POST", "admin/oauth/verify-mfa", bearer, `{"code":"`+recovery[0].(string)+`"}`)
	s.exec(`UPDATE admin_user_mfa SET locked_until = '2026-01-01 00:00:00'`)
	s.want(200, "POST", "admin/oauth/verify-mfa", bearer, `{"code":"`+recovery[0].(string)+`"}`)
}

func TestMailsInTheQueueAreOnlyForSuperAdmins(t *testing.T) {
	t.Parallel()
	s := start(t)
	path := "admin/queue/tasks/{id:1}/payload"
	s.want(403, "GET", path, token("low", "admin:queue:read", "admin:queue"), "")
	s.want(299, "GET", path, token("boss", "super:admin"), "")
}
