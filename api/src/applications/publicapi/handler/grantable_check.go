package handler

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/a-digi/coco-iam/src/applications/publicapi/auth"
	"github.com/a-digi/coco-iam/src/userrules"
	"github.com/a-digi/coco-server/server/request"
	"github.com/a-digi/coco-server/server/response"
)

// callerMayChangeUser checks that the caller could grant every role of the
// user. Who can set the password or the email of a user can sign in as this
// user, so that must not lead to more roles. The caller may always change
// the own account. If the answer is no, the response is already written.
func callerMayChangeUser(reqCtx request.RequestContext, caller *auth.Caller, userID string) bool {
	if userID == caller.UserID {
		return true
	}
	return callerMayGrantAll(reqCtx, caller, `
		SELECT application_id, roles FROM application_user_acl WHERE user_id = ?1 AND is_active = TRUE
		UNION ALL
		SELECT '', roles FROM organization_user_acl WHERE user_id = ?1 AND is_active = TRUE
		UNION ALL
		SELECT '', acl.roles FROM organization_group_acl acl
		  JOIN user_group_members m ON m.group_id = acl.group_id AND m.is_active = TRUE
		 WHERE m.user_id = ?1 AND acl.is_active = TRUE
		UNION ALL
		SELECT acl.application_id, acl.roles FROM application_group_acl acl
		  JOIN user_group_members m ON m.group_id = acl.group_id AND m.is_active = TRUE
		 WHERE m.user_id = ?1 AND acl.is_active = TRUE`, userID)
}

// callerMayAddToGroup checks that the caller could grant every role of the
// group, because a member gets the roles of the group.
func callerMayAddToGroup(reqCtx request.RequestContext, caller *auth.Caller, groupID string) bool {
	return callerMayGrantAll(reqCtx, caller, `
		SELECT application_id, roles FROM application_group_acl WHERE group_id = ?1 AND is_active = TRUE
		UNION ALL
		SELECT '', roles FROM organization_group_acl WHERE group_id = ?1 AND is_active = TRUE`, groupID)
}

// callerMayGrantAll runs query, which returns pairs of application and roles.
// The application is empty for roles of the whole organization.
func callerMayGrantAll(reqCtx request.RequestContext, caller *auth.Caller, query, id string) bool {
	w := reqCtx.GetWriter()
	err := func() error {
		rows, err := caller.OrgDB.Query(query, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var application string
			var raw []byte
			if err := rows.Scan(&application, &raw); err != nil {
				return err
			}
			var roles []string
			if err := json.Unmarshal(raw, &roles); err != nil {
				return err
			}
			// The caller has no grant rights in another application.
			if application != "" && application != caller.ApplicationID && len(roles) > 0 {
				return notGrantable("roles in another application")
			}
			if err := caller.EnsureGrantable(roles); err != nil {
				return notGrantable(err.Error())
			}
		}
		return rows.Err()
	}()
	if reason, ok := err.(notGrantable); ok {
		response.ErrorResponse(w, http.StatusForbidden, string(reason))
		return false
	}
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "failed to read the roles")
		return false
	}
	return true
}

type notGrantable string

func (n notGrantable) Error() string { return string(n) }

// userRulesOf returns the username, email and password rules of the
// organization of the caller.
func userRulesOf(reqCtx request.RequestContext, caller *auth.Caller) (userrules.RuleSet, error) {
	bag, ok := reqCtx.GetDI().(interface {
		Get(key string) (interface{}, bool)
	})
	if !ok {
		return userrules.Defaults(), nil
	}
	raw, _ := bag.Get(userrules.ContextBagKeyStore)
	store, ok := raw.(*userrules.Store)
	if !ok {
		return userrules.Defaults(), nil
	}
	rules, err := store.GetForOrg(caller.OrganizationID)
	if err != nil {
		return userrules.RuleSet{}, fmt.Errorf("read user rules: %w", err)
	}
	return rules, nil
}

// passwordFollowsRules checks a new password of the user. If the answer is
// no, the response is already written.
func passwordFollowsRules(reqCtx request.RequestContext, caller *auth.Caller, db *sql.DB, userID, password string) bool {
	w := reqCtx.GetWriter()
	input := userrules.Input{Password: password}
	if err := db.QueryRow(`SELECT username, email FROM users WHERE id = ?`, userID).Scan(&input.Username, &input.Email); err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "failed to read the user")
		return false
	}
	rules, err := userRulesOf(reqCtx, caller)
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, err.Error())
		return false
	}
	if violations := userrules.ValidatePassword(rules.Password, input); len(violations) > 0 {
		response.ErrorResponse(w, http.StatusBadRequest, strings.Join(violations, " "))
		return false
	}
	return true
}
