package validator

import (
	"slices"

	"github.com/a-digi/coco-iam/src/admin/acl/repository"
	jwt_token "github.com/a-digi/coco-iam/src/auth/security/jwt"
	"github.com/a-digi/coco-server/server/request"
)

// VerifySuperAdminPrivilege is true if the caller is super admin in the
// database. The token alone is not enough, because it still names the role
// for a while after the caller has lost it.
func VerifySuperAdminPrivilege(reqCtx request.RequestContext) bool {
	caller, err := jwt_token.CreateJWTTokenFromHeaders(reqCtx.GetRequest().Header)
	if err != nil || caller.Sub == "" || !slices.Contains(caller.Scopes, string(jwt_token.SuperAdmin)) {
		return false
	}
	held, err := repository.NewUserAclRepository(reqCtx.GetDI().GetDatabaseManager()).FindUserScopes(caller.Sub)
	return err == nil && slices.Contains(held, string(jwt_token.SuperAdmin))
}
