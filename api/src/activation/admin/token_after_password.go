package admin

import (
	"errors"

	"github.com/a-digi/coco-iam/config"
	user_acl_repo "github.com/a-digi/coco-iam/src/admin/acl/repository"
	mfa_query "github.com/a-digi/coco-iam/src/admin/mfa/repository/query"
	"github.com/a-digi/coco-iam/src/auth/oauth"
	oauth_lib "github.com/a-digi/coco-oauth/oauth"
	oauth_model "github.com/a-digi/coco-oauth/oauth/model"
	"github.com/a-digi/coco-orm/orm"
)

// tokenAfterPassword returns the token for an admin who has just set a
// password, or nil if the admin must sign in first. An admin with MFA must
// always sign in, because a new password does not replace the second factor.
func tokenAfterPassword(manager *orm.DatabaseManager, userID string) *oauth_model.TokenResponse {
	if manager == nil {
		return nil
	}
	mfa, err := mfa_query.NewAdminMfaQueryRepo(manager.Connector.DB).FindByAdminUserID(userID)
	if (err != nil && !errors.Is(err, mfa_query.ErrNotFound)) || (mfa != nil && mfa.IsEnabled) {
		return nil
	}
	scopes, err := user_acl_repo.NewUserAclRepository(manager).FindUserScopes(userID)
	if err != nil || len(scopes) == 0 {
		return nil
	}
	cfgBytes, err := config.ReadConfigFile("config.json")
	if err != nil {
		return nil
	}
	cfg, err := oauth_lib.LoadAuthConfigFromBytes(cfgBytes)
	if err != nil {
		return nil
	}
	token, err := oauth.IssueToken(cfg, userID, scopes)
	if err != nil {
		return nil
	}
	return &token
}
