package login

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"time"
)

// The state cookie binds a sign-in to the browser that started it. Without
// it, somebody could start a sign-in with the own account and let another
// person finish it. Each sign-in has its own cookie, so that two tabs do not
// disturb each other.

const stateCookieLifetime = 10 * time.Minute

func stateCookieName(state string) string {
	sum := sha256.Sum256([]byte(state))
	return "coco_iam_signin_" + hex.EncodeToString(sum[:8])
}

func setStateCookie(w http.ResponseWriter, state string) {
	http.SetCookie(w, stateCookie(state, state, int(stateCookieLifetime.Seconds())))
}

func deleteStateCookie(w http.ResponseWriter, state string) {
	http.SetCookie(w, stateCookie(state, "", -1))
}

func stateCookie(state, value string, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     stateCookieName(state),
		Value:    value,
		Path:     "/a/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		// Lax, because the answer of the provider comes from another site.
		SameSite: http.SameSiteLaxMode,
	}
}

func hasStateCookie(r *http.Request, state string) bool {
	cookie, err := r.Cookie(stateCookieName(state))
	return err == nil && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(state)) == 1
}
