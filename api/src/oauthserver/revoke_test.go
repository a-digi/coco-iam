package oauthserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/a-digi/coco-iam/src/oauthserver/entity"
)

func revokeForm(extra map[string]string) *http.Request {
	form := url.Values{}
	form.Set("client_id", "cid-1")
	form.Set("client_secret", "secret")
	form.Set("token", "REFRESH-TOKEN-XYZ")
	for k, v := range extra {
		if v == "" {
			form.Del(k)
		} else {
			form.Set(k, v)
		}
	}
	r := httptest.NewRequest(http.MethodPost, "/oauth/revoke", strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

func TestRevoke_HappyPathReturns200(t *testing.T) {
	rt := &fakeRefresh{findRec: &entity.RefreshToken{ID: "id-1", ClientRowID: "client-row-1"}}
	h := &RevokeHandler{
		ApplicationIDFromRequest: func(_ *http.Request) (string, string, error) {
			return "app-1", "org-1", nil
		},
		Clients: &fakeRegistry2{client: sampleClient()},
		Refresh: rt,
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, revokeForm(nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("want 200, got %d body=%s", rec.Code, rec.Body.String())
	}
	if rt.revokeCalls != 1 {
		t.Errorf("want 1 Revoke call, got %d", rt.revokeCalls)
	}
}

func TestRevoke_UnknownTokenStillReturns200(t *testing.T) {
	// RFC 7009: server returns 200 even for unknown tokens —
	// no enumeration via timing/status differences.
	rt := &fakeRefresh{findErr: entity.ErrRefreshNotFound}
	h := &RevokeHandler{
		ApplicationIDFromRequest: func(_ *http.Request) (string, string, error) {
			return "app-1", "org-1", nil
		},
		Clients: &fakeRegistry2{client: sampleClient()},
		Refresh: rt,
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, revokeForm(map[string]string{"token": "never-issued"}))
	if rec.Code != http.StatusOK {
		t.Errorf("want 200 even for unknown token, got %d", rec.Code)
	}
}

func TestRevoke_RejectsUnknownClient(t *testing.T) {
	h := &RevokeHandler{
		ApplicationIDFromRequest: func(_ *http.Request) (string, string, error) {
			return "app-1", "org-1", nil
		},
		Clients: &fakeRegistry2{err: entity.ErrClientNotFound},
		Refresh: &fakeRefresh{},
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, revokeForm(nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("want 401, got %d", rec.Code)
	}
}

func TestRevoke_MissingTokenReturns400(t *testing.T) {
	h := &RevokeHandler{
		ApplicationIDFromRequest: func(_ *http.Request) (string, string, error) {
			return "app-1", "org-1", nil
		},
		Clients: &fakeRegistry2{client: sampleClient()},
		Refresh: &fakeRefresh{},
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, revokeForm(map[string]string{"token": ""}))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("want 400, got %d", rec.Code)
	}
}

func TestRevoke_RejectsGet(t *testing.T) {
	h := &RevokeHandler{
		ApplicationIDFromRequest: func(_ *http.Request) (string, string, error) {
			return "app-1", "org-1", nil
		},
		Clients: &fakeRegistry2{client: sampleClient()},
		Refresh: &fakeRefresh{},
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/oauth/revoke", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("want 405, got %d", rec.Code)
	}
}

func TestRevoke_OnlyTheOwnClientEndsAToken(t *testing.T) {
	for name, tc := range map[string]struct {
		client                 string
		findErr                error
		wantCode               int
		wantRevoke, wantFamily int
	}{
		"other client":                 {"OTHER-CLIENT", nil, http.StatusBadRequest, 0, 0},
		"other client, replaced token": {"OTHER-CLIENT", entity.ErrReplayDetected, http.StatusBadRequest, 0, 0},
		"own client, replaced token":   {"client-row-1", entity.ErrReplayDetected, http.StatusOK, 0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			rt := &fakeRefresh{findErr: tc.findErr, findRec: &entity.RefreshToken{ID: "id-1", ClientRowID: tc.client}}
			h := &RevokeHandler{
				ApplicationIDFromRequest: func(_ *http.Request) (string, string, error) {
					return "app-1", "org-1", nil
				},
				Clients: &fakeRegistry2{client: sampleClient()},
				Refresh: rt,
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, revokeForm(nil))
			if rec.Code != tc.wantCode || rt.revokeCalls != tc.wantRevoke || rt.revokeFamilyCalls != tc.wantFamily {
				t.Errorf("got %d, %d revoked, %d families", rec.Code, rt.revokeCalls, rt.revokeFamilyCalls)
			}
		})
	}
}
