package oauthserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/a-digi/coco-iam/src/oauthserver/entity"
	"github.com/a-digi/coco-iam/src/oauthserver/pkce"
	"github.com/a-digi/coco-iam/src/oauthserver/scope"
)

// TokenHandler serves POST /oauth/token. Two grants today:
//   - authorization_code (with PKCE verifier)
//   - refresh_token (with rotation)
//
// All other grant types return unsupported_grant_type.
type TokenHandler struct {
	ApplicationIDFromRequest func(r *http.Request) (applicationID, organizationID string, err error)
	Clients                  ClientRegistry
	Codes                    CodeStore
	Refresh                  RefreshStore
	Claims                   UserClaimsReader
	Signer                   TokenSigner
	IssuerFromRequest        func(r *http.Request, applicationID string) string
	Now                      func() time.Time
	// UserMayUseApplication reports whether the user is still
	// assigned to the application. Asked on every renewal, because
	// a refresh token outlives the assignment. Required.
	UserMayUseApplication func(ctx context.Context, appID, userID string) (bool, error)
	// LoadUserRoles returns the roles the user has now. A renewed
	// token loses every role that is not among them. Required.
	LoadUserRoles func(ctx context.Context, appID, userID string) ([]string, error)
}

// A second use right after the first one is a client that asks twice
// at the same moment. It is refused, but it does not end the session.
const replayGrace = 10 * time.Second

// TokenResponse mirrors RFC 6749 §5.1.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	IDToken      string `json:"id_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
}

// @Summary		OAuth token endpoint
// @Description	Issues an access token. Supports authorization_code (with PKCE) and refresh_token grants.
// @Tags			oauth
// @Accept			application/x-www-form-urlencoded
// @Produce		json
// @Param			grant_type		formData	string	true	"Grant type: authorization_code or refresh_token"
// @Param			client_id		formData	string	true	"Client ID"
// @Param			client_secret	formData	string	false	"Client secret"
// @Param			code			formData	string	false	"Authorization code (authorization_code grant)"
// @Param			code_verifier	formData	string	false	"PKCE code verifier (authorization_code grant)"
// @Param			redirect_uri	formData	string	false	"Redirect URI (authorization_code grant)"
// @Param			refresh_token	formData	string	false	"Refresh token (refresh_token grant)"
// @Param			scope			formData	string	false	"Scope (optional narrowing on refresh)"
// @Success		200	{object}	TokenResponse
// @Failure		400	{object}	entity.OAuthErrorResponse
// @Failure		401	{object}	entity.OAuthErrorResponse
// @Router			/{orgSlug}/{wsSlug}/{appSlug}/oauth/token [post]
func (h *TokenHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h == nil || h.Clients == nil || h.Codes == nil ||
		h.Refresh == nil || h.Claims == nil || h.Signer == nil ||
		h.ApplicationIDFromRequest == nil || h.IssuerFromRequest == nil ||
		h.UserMayUseApplication == nil || h.LoadUserRoles == nil {
		writeJSONError(w, entity.ErrCodeServerError, "token handler not configured", http.StatusInternalServerError)
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, entity.ErrCodeInvalidRequest, "POST required", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		writeJSONError(w, entity.ErrCodeInvalidRequest, "invalid form body", http.StatusBadRequest)
		return
	}

	appID, orgID, err := h.ApplicationIDFromRequest(r)
	if err != nil || appID == "" {
		writeJSONError(w, entity.ErrCodeInvalidRequest, "application not resolvable from URL", http.StatusBadRequest)
		return
	}
	clientID := strings.TrimSpace(r.PostFormValue("client_id"))
	clientSecret := r.PostFormValue("client_secret")
	if clientID == "" {
		writeJSONError(w, entity.ErrCodeInvalidRequest, "client_id required", http.StatusBadRequest)
		return
	}
	client, err := h.Clients.FindByClientID(r.Context(), appID, clientID)
	if err != nil {
		if errors.Is(err, entity.ErrClientNotFound) {
			writeJSONError(w, entity.ErrCodeInvalidClient, "unknown client", http.StatusUnauthorized)
			return
		}
		writeJSONError(w, entity.ErrCodeServerError, err.Error(), http.StatusInternalServerError)
		return
	}
	if !client.IsActive {
		writeJSONError(w, entity.ErrCodeInvalidClient, "client is not active", http.StatusUnauthorized)
		return
	}
	if err := h.Clients.VerifySecret(r.Context(), client, clientSecret); err != nil {
		var oe *entity.OAuthError
		if errors.As(err, &oe) {
			writeJSONError(w, oe.Code, oe.Description, oe.Status)
			return
		}
		writeJSONError(w, entity.ErrCodeServerError, err.Error(), http.StatusInternalServerError)
		return
	}

	switch r.PostFormValue("grant_type") {
	case "authorization_code":
		h.handleCode(w, r, client, appID, orgID)
	case "refresh_token":
		h.handleRefresh(w, r, client, appID, orgID)
	case "":
		writeJSONError(w, entity.ErrCodeInvalidRequest, "grant_type required", http.StatusBadRequest)
	default:
		writeJSONError(w, entity.ErrCodeUnsupportedGrantType, "grant_type not supported", http.StatusBadRequest)
	}
}

func (h *TokenHandler) handleCode(w http.ResponseWriter, r *http.Request, client *entity.Client, appID, orgID string) {
	code := r.PostFormValue("code")
	verifier := r.PostFormValue("code_verifier")
	redirect := r.PostFormValue("redirect_uri")
	if code == "" || redirect == "" {
		writeJSONError(w, entity.ErrCodeInvalidRequest, "code and redirect_uri required", http.StatusBadRequest)
		return
	}
	rec, err := h.Codes.ConsumeOnce(r.Context(), code)
	if err != nil {
		if errors.Is(err, entity.ErrCodeNotFound) {
			writeJSONError(w, entity.ErrCodeInvalidGrant, "code not found or already used", http.StatusBadRequest)
			return
		}
		writeJSONError(w, entity.ErrCodeServerError, err.Error(), http.StatusInternalServerError)
		return
	}
	if rec.ClientRowID != client.ID {
		writeJSONError(w, entity.ErrCodeInvalidGrant, "code does not belong to this client", http.StatusBadRequest)
		return
	}
	if rec.RedirectURI != redirect {
		writeJSONError(w, entity.ErrCodeInvalidGrant, "redirect_uri mismatch", http.StatusBadRequest)
		return
	}
	// PKCE is required when a challenge was stored (interactive /authorize
	// flow). When CodeChallenge is empty the code was minted server-side
	// during password login dispatch — no prior client handshake occurred,
	// so there is no verifier to check. This is safe for confidential
	// clients (RFC 9700 §7.5.1).
	if rec.CodeChallenge != "" {
		if verifier == "" {
			writeJSONError(w, entity.ErrCodeInvalidRequest, "code_verifier required", http.StatusBadRequest)
			return
		}
		if err := pkce.Verify(rec.CodeChallenge, rec.CodeChallengeMethod, verifier); err != nil {
			writeJSONError(w, entity.ErrCodeInvalidGrant, "PKCE verifier mismatch", http.StatusBadRequest)
			return
		}
	}
	h.issueAndRespond(w, r, client, appID, orgID, rec.UserID, rec.Scopes, rec.Nonce, nil)
}

func (h *TokenHandler) handleRefresh(w http.ResponseWriter, r *http.Request, client *entity.Client, appID, orgID string) {
	raw := r.PostFormValue("refresh_token")
	if raw == "" {
		writeJSONError(w, entity.ErrCodeInvalidRequest, "refresh_token required", http.StatusBadRequest)
		return
	}
	rec, err := h.Refresh.FindUnconsumed(r.Context(), raw)
	if err != nil {
		if errors.Is(err, entity.ErrReplayDetected) {
			// Nobody knows whether the thief or the owner holds the
			// newest token, so all of them end (RFC 9700 §4.14.2).
			if rec.ClientRowID == client.ID && !h.replacedJustNow(rec) {
				if err := h.Refresh.RevokeFamily(r.Context(), rec.ID); err != nil {
					writeJSONError(w, entity.ErrCodeServerError, "could not end the session", http.StatusInternalServerError)
					return
				}
			}
			writeJSONError(w, entity.ErrCodeInvalidGrant, "refresh token replay detected", http.StatusBadRequest)
			return
		}
		if errors.Is(err, entity.ErrRefreshNotFound) {
			writeJSONError(w, entity.ErrCodeInvalidGrant, "refresh token invalid or expired", http.StatusBadRequest)
			return
		}
		writeJSONError(w, entity.ErrCodeServerError, err.Error(), http.StatusInternalServerError)
		return
	}
	if rec.ClientRowID != client.ID {
		writeJSONError(w, entity.ErrCodeInvalidGrant, "refresh token does not belong to this client", http.StatusBadRequest)
		return
	}
	// The assignment and the roles may have changed since the
	// refresh token was issued.
	allowed, err := h.UserMayUseApplication(r.Context(), appID, rec.UserID)
	if err != nil {
		writeJSONError(w, entity.ErrCodeServerError, "could not check the application access", http.StatusInternalServerError)
		return
	}
	if !allowed {
		writeJSONError(w, entity.ErrCodeInvalidGrant, "user is not assigned to this application", http.StatusBadRequest)
		return
	}
	roles, err := h.LoadUserRoles(r.Context(), appID, rec.UserID)
	if err != nil {
		writeJSONError(w, entity.ErrCodeServerError, "could not load the user roles", http.StatusInternalServerError)
		return
	}
	// Optional scope narrowing — caller may request a subset
	// of the originally granted scopes (RFC 6749 §6).
	requested := scope.Parse(r.PostFormValue("scope"))
	final := rec.Scopes
	if len(requested) > 0 {
		if !scope.IsSubset(requested, rec.Scopes) {
			writeJSONError(w, entity.ErrCodeInvalidScope, "scope cannot be widened on refresh", http.StatusBadRequest)
			return
		}
		final = requested
	}
	// Keep what the client may request plus the roles the user
	// still has. Nothing is added: a new role needs a new sign-in.
	final = scope.FilterAllowed(final, slices.Concat(client.AllowedScopes, roles))

	h.issueAndRespond(w, r, client, appID, orgID, rec.UserID, final, "", rec)
}

func (h *TokenHandler) replacedJustNow(rec *entity.RefreshToken) bool {
	replaced, err := time.Parse(time.RFC3339Nano, rec.RevokedAt)
	return err == nil && h.now().Before(replaced.Add(replayGrace))
}

// issueAndRespond mints the access (+ optional id + refresh)
// triple and writes the JSON response. On a renewal, used is the
// refresh token that the new one replaces.
func (h *TokenHandler) issueAndRespond(w http.ResponseWriter, r *http.Request, client *entity.Client, appID, orgID, userID string, scopes []string, nonce string, used *entity.RefreshToken) {
	now := h.now()
	accessTTL := time.Duration(client.AccessTokenTTL) * time.Second
	if accessTTL <= 0 {
		accessTTL = time.Hour
	}
	issuer := h.IssuerFromRequest(r, appID)

	accessExp := now.Add(accessTTL).Unix()
	accessClaims := map[string]any{
		"iss":   issuer,
		"sub":   userID,
		"aud":   client.ClientID,
		"iat":   now.Unix(),
		"nbf":   now.Unix(),
		"exp":   accessExp,
		"scope": scope.Join(scopes),
		"jti":   randJTI(),
	}
	access, err := h.Signer.SignAccessToken(r.Context(), appID, accessClaims)
	if err != nil {
		writeJSONError(w, entity.ErrCodeServerError, err.Error(), http.StatusInternalServerError)
		return
	}
	resp := TokenResponse{
		AccessToken: access,
		TokenType:   "Bearer",
		ExpiresIn:   int(accessTTL.Seconds()),
		Scope:       scope.Join(scopes),
	}
	if scope.TriggersOIDC(scopes) {
		idClaims, err := h.buildIDTokenClaims(r.Context(), issuer, client, orgID, userID, scopes, accessExp, nonce, access)
		if err != nil {
			writeJSONError(w, entity.ErrCodeServerError, err.Error(), http.StatusInternalServerError)
			return
		}
		idToken, err := h.Signer.SignIDToken(r.Context(), appID, idClaims)
		if err != nil {
			writeJSONError(w, entity.ErrCodeServerError, err.Error(), http.StatusInternalServerError)
			return
		}
		resp.IDToken = idToken
	}
	if scope.TriggersOfflineAccess(scopes) {
		ttl := time.Duration(client.RefreshTokenTTL) * time.Second
		var raw string
		if used != nil {
			raw, _, err = h.Refresh.Rotate(r.Context(), used, scopes, ttl)
		} else {
			raw, _, err = h.Refresh.Mint(r.Context(), client.ID, appID, userID, scopes, ttl)
		}
		if errors.Is(err, entity.ErrReplayDetected) {
			writeJSONError(w, entity.ErrCodeInvalidGrant, "refresh token replay detected", http.StatusBadRequest)
			return
		}
		if err != nil {
			writeJSONError(w, entity.ErrCodeServerError, err.Error(), http.StatusInternalServerError)
			return
		}
		resp.RefreshToken = raw
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	_ = json.NewEncoder(w).Encode(resp)
}

func (h *TokenHandler) buildIDTokenClaims(ctx context.Context, issuer string, client *entity.Client, orgID, userID string, scopes []string, accessExp int64, nonce, accessToken string) (map[string]any, error) {
	claims := map[string]any{
		"iss":     issuer,
		"sub":     userID,
		"aud":     client.ClientID,
		"iat":     h.now().Unix(),
		"exp":     accessExp,
		"at_hash": accessTokenHash(accessToken),
	}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	user, err := h.Claims.LoadClaims(ctx, orgID, userID, scopes)
	if err != nil {
		return nil, err
	}
	for k, v := range user {
		claims[k] = v
	}
	return claims, nil
}

func (h *TokenHandler) now() time.Time {
	if h.Now != nil {
		return h.Now()
	}
	return time.Now()
}

// accessTokenHash computes the OIDC at_hash claim: the
// base64url-no-pad encoding of the leftmost half of the
// SHA-256 of the access token bytes.
func accessTokenHash(accessToken string) string {
	sum := sha256.Sum256([]byte(accessToken))
	return base64.RawURLEncoding.EncodeToString(sum[:len(sum)/2])
}

// randJTI returns a fresh opaque jti claim. 16 random bytes →
// 22 chars base64url, plenty of entropy.
func randJTI() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}
