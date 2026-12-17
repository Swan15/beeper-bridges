package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

func oauthConfig(send, modify bool) (*oauth2.Config, error) {
	c := &oauth2.Config{ClientID: os.Getenv("GOOGLE_CLIENT_ID"), ClientSecret: os.Getenv("GOOGLE_CLIENT_SECRET"), Endpoint: google.Endpoint,
		Scopes: []string{"https://www.googleapis.com/auth/gmail.readonly"}}
	if modify {
		c.Scopes = []string{"https://www.googleapis.com/auth/gmail.modify"}
	} else if send {
		c.Scopes = append(c.Scopes, "https://www.googleapis.com/auth/gmail.send")
	}
	if c.ClientID == "" || c.ClientSecret == "" {
		return nil, errors.New("set GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET")
	}
	return c, nil
}

func tokenPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "beeper-gmail", "refresh-token"), nil
}

// Only a local browser can complete the OAuth flow. Neither the authorization
// code nor the refresh token travels through Matrix.
func authorize(send, modify bool) error {
	if os.Getenv("BEEPER_GMAIL_FRESH") == "1" {
		path, err := tokenPath()
		if err != nil {
			return err
		}
		if _, err = os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return errors.New("fresh setup requires an unused Gmail session path")
		}
	}
	cfg, err := oauthConfig(send, modify)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	cfg.RedirectURL = "http://" + listener.Addr().String() + "/callback"
	state, verifier := rand.Text(), oauth2.GenerateVerifier()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	codes := make(chan string, 1)
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: callbackHandler(state, codes)}
	defer server.Shutdown(context.Background())
	go server.Serve(listener)
	fmt.Println("Open in a browser on this machine within five minutes:")
	fmt.Println(cfg.AuthCodeURL(state, oauth2.AccessTypeOffline, oauth2.ApprovalForce, oauth2.S256ChallengeOption(verifier)))
	var code string
	select {
	case code = <-codes:
	case <-ctx.Done():
		return ctx.Err()
	}
	token, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil || token.RefreshToken == "" {
		return errors.New("Google did not grant offline access")
	}
	if granted, ok := token.Extra("scope").(string); ok {
		for _, s := range cfg.Scopes {
			if !strings.Contains(" "+granted+" ", " "+s+" ") {
				return errors.New("missing requested Gmail permission")
			}
		}
	}
	// Never replace a working session with a grant for another account.
	if modify || os.Getenv("BEEPER_GMAIL_LOGIN_ID") != "" {
		if _, ok := token.Extra("scope").(string); !ok {
			return errors.New("Google did not confirm Gmail access")
		}
		if err = verifyGrantAccount(ctx, cfg, token); err != nil {
			return err
		}
	}
	if err = saveRefreshToken(token.RefreshToken); err != nil {
		return err
	}
	fmt.Println("Gmail authorized. Start or restart the bridge.")
	return nil
}

func saveRefreshToken(refresh string) error {
	path, err := tokenPath()
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".new-token-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(refresh)
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if os.Getenv("BEEPER_GMAIL_FRESH") == "1" {
		return os.Link(file.Name(), path)
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return err
	}

	return nil
}

func callbackHandler(state string, codes chan<- string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/callback" || q.Get("state") != state || q.Get("code") == "" {
			http.Error(w, "Invalid or declined authorization", http.StatusBadRequest)
			return
		}
		select {
		case codes <- q.Get("code"):
			fmt.Fprint(w, "Return to the terminal to check the result.")
		default:
			http.Error(w, "Already received", http.StatusConflict)
		}
	})
}

const gmailBase = "https://gmail.googleapis.com/gmail/v1/users/me/"

func openGmail(ctx context.Context, send, modify bool) (gmail, error) {
	cfg, err := oauthConfig(send, modify)
	if err != nil {
		return gmail{}, err
	}
	path, err := tokenPath()
	if err != nil {
		return gmail{}, err
	}
	refresh, err := os.ReadFile(path)
	if err != nil || len(refresh) == 0 {
		return gmail{}, errors.New("run beeper-gmail authorize first")
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: 30 * time.Second})
	client := cfg.Client(ctx, &oauth2.Token{RefreshToken: string(refresh)})
	client.Timeout = 45 * time.Second
	return gmail{http: client, base: gmailBase}, nil
}

func verifyGrantAccount(ctx context.Context, cfg *oauth2.Config, token *oauth2.Token) error {
	expected := os.Getenv("BEEPER_GMAIL_LOGIN_ID")
	if expected == "" {
		path, err := tokenPath()
		if err != nil {
			return err
		}
		if _, err = os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return nil
		} else if err != nil {
			return err
		}
		old, err := openGmail(ctx, false, false)
		if err != nil {
			return err
		}
		current, err := old.profile(ctx)
		if err != nil {
			return errors.New("could not verify the existing Gmail account, set BEEPER_GMAIL_LOGIN_ID to the saved user_login.id")
		}
		expected = string(accountID(current.EmailAddress))
	}
	if token.AccessToken == "" {
		return errors.New("missing Gmail access token")
	}
	fresh := gmail{http: cfg.Client(ctx, token), base: gmailBase}
	next, err := fresh.profile(ctx)
	if err != nil || expected != string(accountID(next.EmailAddress)) {
		return errors.New("choose the expected Gmail account for this bridge")
	}
	return nil
}
