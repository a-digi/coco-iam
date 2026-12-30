package acl

import (
	"net/http"
	"slices"

	"github.com/a-digi/coco-iam/src/admin/acl/repository"
	jwt_token "github.com/a-digi/coco-iam/src/auth/security/jwt"
	"github.com/a-digi/coco-server/server/request"
	"github.com/a-digi/coco-server/server/response"
)

// CallerMayChange checks that the caller has every role of the admin userID.
// Who can set the password or the email of an admin can sign in as this
// admin, so that must not lead to more roles. isSuperAdmin is the flag of
// that admin, because an inactive super admin has no roles in the database.
// If the answer is no, the response is already written.
func CallerMayChange(reqCtx request.RequestContext, w http.ResponseWriter, userID string, isSuperAdmin bool) bool {
	caller, err := jwt_token.CreateJWTTokenFromHeaders(reqCtx.GetRequest().Header)
	if err != nil || caller.Sub == "" {
		response.ErrorResponse(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	if caller.Sub == userID {
		return true
	}
	roles := repository.NewUserAclRepository(reqCtx.GetDI().GetDatabaseManager())
	held, err := roles.FindUserScopes(caller.Sub)
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "failed to read your roles")
		return false
	}
	if slices.Contains(held, string(jwt_token.SuperAdmin)) {
		return true
	}
	target, err := roles.FindUserScopes(userID)
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "failed to read the roles of the user")
		return false
	}
	if isSuperAdmin {
		target = append(target, string(jwt_token.SuperAdmin))
	}
	for _, role := range target {
		if !slices.Contains(held, role) {
			response.ErrorResponse(w, http.StatusForbidden, "this user has roles that you do not have: "+role)
			return false
		}
	}
	return true
}
