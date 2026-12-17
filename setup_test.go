package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"golang.org/x/oauth2"
)

type fakeGoogle func(*http.Request) (*http.Response, error)

func (f fakeGoogle) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFreshAccountGuard(t *testing.T) {
	isolateSession(t)
	t.Setenv("BEEPER_GMAIL_LOGIN_ID", string(accountID("personal@example.com")))
	if err := verifyGrantAccount(t.Context(), &oauth2.Config{}, &oauth2.Token{}); err == nil {
		t.Fatal("fresh instance accepted unverified Google account")
	}
	for _, email := range []string{"work@example.com", "personal@example.com"} {
		transport := fakeGoogle(func(req *http.Request) (*http.Response, error) {
			if req.Method != "GET" || req.URL.Path != "/gmail/v1/users/me/profile" {
				t.Fatal("unexpected Gmail request")
			}
			w := httptest.NewRecorder()
			fmt.Fprintf(w, `{"emailAddress":%q,"historyId":"1"}`, email)
			return w.Result(), nil
		})
		ctx := context.WithValue(t.Context(), oauth2.HTTPClient, &http.Client{Transport: transport})
		err := verifyGrantAccount(ctx, &oauth2.Config{}, &oauth2.Token{AccessToken: "test"})
		if (err == nil) != (email == "personal@example.com") {
			t.Fatal("wrong account validation", err)
		}
	}
}

func TestConnectOwner(t *testing.T) {
	br, c, _ := runtimeBridge(t)
	c.maintenance = "test"
	t.Setenv("BEEPER_GMAIL_LOGIN_ID", "")
	if c.connectOwner(br) == nil {
		t.Fatal("missing pin allowed")
	}
	t.Setenv("BEEPER_GMAIL_LOGIN_ID", string(accountID("personal@example.com")))
	if c.connectOwner(br) == nil {
		t.Fatal("unexpected account accepted")
	}
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/profile" || r.Method != "GET" {
			t.Error("unexpected Gmail request")
		}
		fmt.Fprint(w, `{"emailAddress":"personal@example.com","historyId":"1"}`)
	})
	for range 2 {
		if err := c.connectOwner(br); err != nil {
			t.Fatal(err)
		}
	}
	u, err := br.GetUserByMXID(t.Context(), c.cfg.Owner)
	if err != nil || len(u.GetUserLogins()) != 1 || u.GetUserLogins()[0].ID != accountID("personal@example.com") {
		t.Fatal("wrong login", err)
	}
	t.Cleanup(u.GetUserLogins()[0].BridgeState.Destroy)
}

func TestRefuseOccupiedDatabase(t *testing.T) {
	c, _ := runtimeClient(t)
	c.cfg.Owner = "@another:example.org"
	t.Setenv("BEEPER_GMAIL_LOGIN_ID", string(accountID("personal@example.com")))
	c.maintenance = "test"
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("should reject occupied database before contacting Gmail")
	})
	if err := c.connectOwner(c.login.Bridge); err == nil {
		t.Fatal("allowed login in occupied database")
	}
}

func TestFreshGrantCannotReplaceSession(t *testing.T) {
	isolateSession(t)
	t.Setenv("BEEPER_GMAIL_FRESH", "1")
	if err := saveRefreshToken("old"); err != nil {
		t.Fatal(err)
	}
	if err := saveRefreshToken("new"); err == nil {
		t.Fatal("replaced existing grant")
	}
	path, _ := tokenPath()
	if got, err := os.ReadFile(path); err != nil || string(got) != "old" {
		t.Fatal("original session changed")
	}
}

func isolateSession(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "APPDATA"} {
		t.Setenv(key, dir)
	}
}
