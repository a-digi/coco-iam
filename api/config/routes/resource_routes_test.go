package routes

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/a-digi/coco-server/server/routing"
	"gopkg.in/yaml.v3"
)

// Every resource address of the admin app needs its own route. The router
// takes {res:<name>} literally, so a missing route answers 404.
func TestEveryAddressOfTheAdminAppHasItsOwnRoute(t *testing.T) {
	files, err := filepath.Glob("*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no route files: %v", err)
	}
	patterns := map[string][]string{}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var parsed routing.RoutesYAML
		if err := yaml.Unmarshal(content, &parsed); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, route := range parsed.Routes {
			collectPatterns(route, "", patterns)
		}
	}
	resource := regexp.MustCompile(`\{res:\w+\}`)
	for _, call := range []struct{ method, address string }{
		{"GET", "admin/queue/{res:queue_tasks}"},
		{"GET", "admin/queue/{res:queue_tasks}/{id:1}"},
		{"GET", "admin/{res:admin_acl}"},
		{"POST", "admin/{res:admin_acl}"},
		{"PATCH", "admin/{res:admin_acl}/{id:1}"},
		{"GET", "admin/{res:admin_group_acl}"},
		{"POST", "admin/{res:admin_group_acl}"},
		{"PATCH", "admin/{res:admin_group_acl}/{id:1}"},
		{"GET", "admin/{res:admin_group_members}"},
		{"POST", "admin/{res:admin_group_members}"},
		{"DELETE", "admin/{res:admin_group_members}/{id:1}"},
		{"GET", "admin/{res:admin_groups}"},
		{"POST", "admin/{res:admin_groups}"},
		{"DELETE", "admin/{res:admin_groups}/{id:1}"},
		{"GET", "admin/{res:admin_groups}/{id:1}"},
		{"PATCH", "admin/{res:admin_groups}/{id:1}"},
		{"GET", "admin/{res:users}"},
		{"POST", "admin/{res:users}"},
		{"DELETE", "admin/{res:users}/{id:1}"},
		{"GET", "admin/{res:users}/{id:1}"},
		{"PATCH", "admin/{res:users}/{id:1}"},
		{"GET", "applications/{res:application_scopes}"},
		{"POST", "applications/{res:application_scopes}"},
		{"DELETE", "applications/{res:application_scopes}/{id:1}"},
		{"PATCH", "applications/{res:application_scopes}/{id:1}"},
		{"GET", "applications/{res:application_user_acl}"},
		{"POST", "applications/{res:application_user_acl}"},
		{"DELETE", "applications/{res:application_user_acl}/{id:1}"},
		{"PATCH", "applications/{res:application_user_acl}/{id:1}"},
		{"GET", "applications/{res:applications}"},
		{"POST", "applications/{res:applications}"},
		{"DELETE", "applications/{res:applications}/{id:1}"},
		{"GET", "applications/{res:applications}/{id:1}"},
		{"PATCH", "applications/{res:applications}/{id:1}"},
		{"GET", "applications/{res:applications}/{id:1}/analytics/users-count"},
		{"GET", "applications/{res:applications}/{id:1}/api-credentials"},
		{"POST", "applications/{res:applications}/{id:1}/api-credentials"},
		{"POST", "applications/{res:applications}/{id:1}/api-credentials/1/revoke"},
		{"GET", "applications/{res:applications}/{id:1}/keys"},
		{"POST", "applications/{res:applications}/{id:1}/keys/1/deactivate"},
		{"POST", "applications/{res:applications}/{id:1}/keys/activate-pending"},
		{"POST", "applications/{res:applications}/{id:1}/keys/discard-pending"},
		{"POST", "applications/{res:applications}/{id:1}/keys/regenerate"},
		{"GET", "applications/{res:applications}/{id:1}/login-log/archives"},
		{"GET", "applications/{res:applications}/{id:1}/login-settings"},
		{"PATCH", "applications/{res:applications}/{id:1}/login-settings"},
		{"POST", "applications/{res:applications}/{id:1}/login-template/assets"},
		{"GET", "applications/{res:applications}/{id:1}/media"},
		{"GET", "applications/{res:applications}/{id:1}/oauth-clients"},
		{"POST", "applications/{res:applications}/{id:1}/oauth-clients"},
		{"DELETE", "applications/{res:applications}/{id:1}/oauth-clients/1"},
		{"PATCH", "applications/{res:applications}/{id:1}/oauth-clients/1"},
		{"POST", "applications/{res:applications}/{id:1}/oauth-clients/1/rotate-secret"},
		{"GET", "applications/{res:applications}/{id:1}/oauth-providers"},
		{"POST", "applications/{res:applications}/{id:1}/oauth-providers"},
		{"DELETE", "applications/{res:applications}/{id:1}/oauth-providers/1"},
		{"PATCH", "applications/{res:applications}/{id:1}/oauth-providers/1"},
		{"GET", "applications/{res:applications}/{id:1}/registration-fields"},
		{"PUT", "applications/{res:applications}/{id:1}/registration-fields"},
		{"GET", "applications/{res:applications}/{id:1}/scopes/export"},
		{"GET", "applications/{res:applications}/{id:1}/slugs"},
		{"GET", "organizations/{res:organization_group_acl}"},
		{"POST", "organizations/{res:organization_group_acl}"},
		{"PATCH", "organizations/{res:organization_group_acl}/{id:1}"},
		{"GET", "organizations/{res:organization_group_members}"},
		{"POST", "organizations/{res:organization_group_members}"},
		{"DELETE", "organizations/{res:organization_group_members}/{id:1}"},
		{"GET", "organizations/{res:organization_groups}"},
		{"POST", "organizations/{res:organization_groups}"},
		{"DELETE", "organizations/{res:organization_groups}/{id:1}"},
		{"GET", "organizations/{res:organization_groups}/{id:1}"},
		{"PATCH", "organizations/{res:organization_groups}/{id:1}"},
		{"GET", "organizations/{res:organization_user_acl}"},
		{"POST", "organizations/{res:organization_user_acl}"},
		{"PATCH", "organizations/{res:organization_user_acl}/{id:1}"},
		{"GET", "organizations/{res:organization_users}"},
		{"POST", "organizations/{res:organization_users}"},
		{"DELETE", "organizations/{res:organization_users}/{id:1}"},
		{"GET", "organizations/{res:organization_users}/{id:1}"},
		{"PATCH", "organizations/{res:organization_users}/{id:1}"},
		{"POST", "organizations/{res:organization_users}/{id:1}/resend-activation"},
		{"GET", "organizations/{res:organizations}"},
		{"POST", "organizations/{res:organizations}"},
		{"DELETE", "organizations/{res:organizations}/{id:1}"},
		{"GET", "organizations/{res:organizations}/{id:1}"},
		{"PATCH", "organizations/{res:organizations}/{id:1}"},
		{"GET", "organizations/{res:organizations}/{id:1}/profile-fields"},
		{"POST", "organizations/{res:organizations}/{id:1}/profile-fields"},
		{"POST", "organizations/{res:organizations}/{id:1}/profile-fields/reorder"},
		{"DELETE", "organizations/{res:organizations}/{id:1}/profile-fields/{fieldId:1}"},
		{"PATCH", "organizations/{res:organizations}/{id:1}/profile-fields/{fieldId:1}"},
		{"GET", "organizations/{res:organizations}/{id:1}/user-rules"},
		{"PATCH", "organizations/{res:organizations}/{id:1}/user-rules"},
		{"GET", "organizations/{res:organizations}/{id:1}/users/{userId:1}/profile"},
		{"PUT", "organizations/{res:organizations}/{id:1}/users/{userId:1}/profile"},
		{"GET", "workspaces/{res:workspaces}"},
		{"POST", "workspaces/{res:workspaces}"},
		{"DELETE", "workspaces/{res:workspaces}/{id:1}"},
		{"GET", "workspaces/{res:workspaces}/{id:1}"},
		{"PATCH", "workspaces/{res:workspaces}/{id:1}"},
	} {
		found := false
		for _, pattern := range patterns[call.method] {
			if routing.MatchPath(pattern, "/api/v1/"+call.address) && resource.FindString(pattern) == resource.FindString(call.address) {
				found = true
			}
		}
		if !found {
			t.Errorf("no route for %s %s", call.method, call.address)
		}
	}
}

func collectPatterns(route routing.RouteConfig, prefix string, patterns map[string][]string) {
	path := strings.TrimSuffix(prefix, "/") + "/" + strings.TrimPrefix(route.Path, "/")
	if route.Executor != "" {
		patterns[route.Method] = append(patterns[route.Method], path)
	}
	for _, child := range route.Children {
		collectPatterns(child, path, patterns)
	}
}

// A typing mistake in strictLimitPaths would switch the limit off without an
// error.
func TestEveryStrictLimitPathIsARoute(t *testing.T) {
	files, err := filepath.Glob("*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	patterns := map[string][]string{}
	for _, file := range files {
		content, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var parsed routing.RoutesYAML
		if err := yaml.Unmarshal(content, &parsed); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		for _, route := range parsed.Routes {
			collectPatterns(route, "", patterns)
		}
	}
	for _, path := range strictLimitPaths {
		if !slices.Contains(patterns["POST"], path) {
			t.Errorf("no route for POST %s", path)
		}
	}
}
