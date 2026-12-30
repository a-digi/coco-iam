package renew

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/a-digi/coco-iam/config"
	user_acl_repo "github.com/a-digi/coco-iam/src/admin/acl/repository"
	"github.com/a-digi/coco-iam/src/auth/oauth"
	oauth_lib "github.com/a-digi/coco-oauth/oauth"
	"github.com/a-digi/coco-server/server/request"
	"github.com/a-digi/coco-server/server/response"
)

type TokenRenewHandler struct{}

type TokenRenewRequest struct {
	RefreshToken string `json:"refresh_token"`
}

// @Summary     Renew OAuth token
// @Tags        auth
// @Produce     json
// @Success     200 {object} interface{}
// @Failure     400,401,403,500 {object} map[string]interface{}
// @Router      /admin/oauth/renew [post]
func (h *TokenRenewHandler) ServeHTTP(reqCtx request.RequestContext) {
	w := reqCtx.GetWriter()
	r := reqCtx.GetRequest()

	var req TokenRenewRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()

	if err := dec.Decode(&req); err != nil {
		response.ErrorResponse(w, http.StatusBadRequest, "invalid JSON body")
		return
	}

	if req.RefreshToken == "" {
		response.ErrorResponse(w, http.StatusBadRequest, "refresh_token is required")
		return
	}

	cfgBytes, err := config.ReadConfigFile("config.json")
	if err != nil {
		msg := "oauth error #1: " + err.Error()
		response.ErrorResponse(w, http.StatusInternalServerError, msg)
		return
	}

	cfg, err := oauth_lib.LoadAuthConfigFromBytes(cfgBytes)
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "token validator error")
		return
	}

	validator, err := oauth_lib.NewValidatorFromConfig(cfg)
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "token validator error")
		return
	}

	sub, scopes, expiry, err := validator.Validate(req.RefreshToken)
	if err != nil || sub == "" {
		response.ErrorResponse(w, http.StatusUnauthorized, "invalid refresh token")
		return
	}

	if expiry.Add(15 * time.Minute).Before(time.Now()) {
		response.ErrorResponse(w, http.StatusUnauthorized, "refresh token expired")
		return
	}

	manager := reqCtx.GetDI().GetDatabaseManager()
	if manager == nil || manager.Connector == nil || manager.Connector.DB == nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "database manager not available")
		return
	}
	allowed, err := mayRenew(manager.Connector.DB, sub, scopes, expiry.Add(-oauth.ProvideTimeToLive()))
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "failed to read account state")
		return
	}
	if !allowed {
		response.ErrorResponse(w, http.StatusUnauthorized, "please sign in again")
		return
	}
	// Read again, so that a role taken away ends with the next renewal.
	current, err := user_acl_repo.NewUserAclRepository(manager).FindUserScopes(sub)
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "failed to get user scopes")
		return
	}
	if len(current) == 0 {
		response.ErrorResponse(w, http.StatusUnauthorized, "please sign in again")
		return
	}

	tokenResp, err := oauth.IssueToken(cfg, sub, current)
	if err != nil {
		response.ErrorResponse(w, http.StatusInternalServerError, "token signing failed")
		return
	}

	response.SuccessResponse(w, http.StatusOK, tokenResp)
}

// mayRenew says no for a token of an unfinished sign-in ("system:..."), for
// an admin who is deleted, inactive or must change the password, and for a
// token from before the last password change.
func mayRenew(db *sql.DB, userID string, scopes []string, issuedAt time.Time) (bool, error) {
	for _, scope := range scopes {
		if strings.HasPrefix(scope, "system:") {
			return false, nil
		}
	}
	var isActive, mustChange bool
	var passwordChangedAt sql.NullTime
	err := db.QueryRow(
		`SELECT u.is_active, u.must_change_password, p.changed_at
		 FROM admin_users u LEFT JOIN admin_auth_password p ON p.user_id = u.id
		 WHERE u.id = ?`, userID,
	).Scan(&isActive, &mustChange, &passwordChangedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !isActive || mustChange {
		return false, nil
	}
	return !passwordChangedAt.Valid || !issuedAt.Before(passwordChangedAt.Time.Truncate(time.Second)), nil
}
