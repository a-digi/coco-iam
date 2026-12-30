package authentication

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/a-digi/coco-iam/src/applications/loginpage"
)

func TestDispatchSendsTheTokensOnlyToTheConfiguredAddress(t *testing.T) {
	stolen := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { stolen = true }))
	defer other.Close()
	configured := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer configured.Close()
	if _, err := dispatchRedirect(loginpage.Settings{RedirectURL: configured.URL, RedirectMethod: http.MethodPost, RedirectSecret: "s"}, "access", "refresh"); err == nil {
		t.Error("a redirect must be an error")
	}
	if stolen {
		t.Error("the tokens went to another address")
	}
}

func TestDispatchRefusesLinkLocalAddresses(t *testing.T) {
	for _, address := range []string{"169.254.169.254", "[fe80::1]", "[::ffff:169.254.169.254]", "0.0.0.0"} {
		resp, err := dispatchClient.Get("http://" + address + ":9/")
		if err == nil {
			resp.Body.Close()
		}
		if err == nil || !strings.Contains(err.Error(), "is not allowed") {
			t.Errorf("%s: want it refused, got %v", address, err)
		}
	}
}
