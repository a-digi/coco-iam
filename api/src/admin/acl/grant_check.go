package acl

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"

	"github.com/a-digi/coco-iam/src/admin/acl/repository"
	"github.com/a-digi/coco-iam/src/admin/acl/repository/query"
	"github.com/a-digi/coco-iam/src/admin/groups/entity"
	jwt_token "github.com/a-digi/coco-iam/src/auth/security/jwt"
	"github.com/a-digi/coco-lift/resource/uri"
	"github.com/a-digi/coco-orm/orm"
	"github.com/a-digi/coco-orm/orm/model"
	"github.com/a-digi/coco-server/server/request"
	"github.com/a-digi/coco-server/server/response"
)

// callerMayGrant checks that the caller has every role that is new in
// after. Without this check, everybody who may assign roles could become
// super admin. A super admin may grant every role. If the answer is no, the
// response is already written.
func callerMayGrant(reqCtx request.RequestContext, w http.ResponseWriter, before, after []string) bool {
	caller, err := jwt_token.CreateJWTTokenFromHeaders(reqCtx.GetRequest().Header)
	if err != nil || caller.Sub == "" {
		response.ErrorResponse(w, http.StatusUnauthorized, "unauthorized")
		return false
	}
	// Read from the database, because the token can still name roles that
	// the caller has lost.
	held, err := repository.NewUserAclRepository(reqCtx.GetDI().GetDatabaseManager()).FindUserScopes(caller.Sub)
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "failed to read your roles")
		return false
	}
	if slices.Contains(held, string(jwt_token.SuperAdmin)) {
		return true
	}
	for _, role := range after {
		if !slices.Contains(before, role) && !slices.Contains(held, role) {
			response.ErrorResponse(w, http.StatusForbidden, "you can only grant roles that you have yourself: "+role)
			return false
		}
	}
	return true
}

func activeRoles(stored json.RawMessage, isActive bool) []string {
	var roles []string
	if !isActive || json.Unmarshal(stored, &roles) != nil {
		return nil
	}
	return roles
}

// CheckGroupRoles runs next only if the caller may grant all roles of the
// group, because a member gets the roles of the group.
func CheckGroupRoles(next func(reqCtx request.RequestContext)) func(reqCtx request.RequestContext) {
	return func(reqCtx request.RequestContext) {
		w, r := reqCtx.GetWriter(), reqCtx.GetRequest()
		db, ok := resolveDB(reqCtx, w)
		if !ok {
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			response.ErrorResponse(w, http.StatusBadRequest, "failed to read body")
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var member entity.AdminGroupMember
		if err := json.Unmarshal(body, &member); err != nil {
			response.ErrorResponse(w, http.StatusBadRequest, "invalid JSON body")
			return
		}
		groupIDs := []string{member.GroupID}

		if r.Method != http.MethodPost {
			key, id := uri.ExtractKeyAndValueFromURI(r.URL.Path)
			if key != "id" {
				response.ErrorResponse(w, http.StatusBadRequest, "membership id missing from path")
				return
			}
			var stored []entity.AdminGroupMember
			if err := orm.FindByQuery(reqCtx.GetDI().GetDatabaseManager(), model.SelectQuery{
				Entity:  &stored,
				Filters: []model.Filter{{Column: "id", Value: id, Type: model.FilterTypeExactMatch}},
			}); err != nil {
				response.ErrorResponse(w, http.StatusInternalServerError, "failed to fetch membership")
				return
			}
			for _, m := range stored {
				groupIDs = append(groupIDs, m.GroupID)
			}
		}

		var roles []string
		for _, groupID := range groupIDs {
			entries, err := query.NewAdminGroupAclQueryRepo(db).FindByGroupID(groupID)
			if err != nil {
				response.ErrorResponse(w, http.StatusInternalServerError, "failed to fetch the roles of the group")
				return
			}
			for _, e := range entries {
				roles = append(roles, activeRoles(e.Roles, e.IsActive)...)
			}
		}
		if callerMayGrant(reqCtx, w, nil, roles) {
			next(reqCtx)
		}
	}
}
