package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/html"
)

type person struct {
	ID   int64
	Name string
	Kind string `json:"personable_type"`
}
type ping struct {
	ID      int64
	Title   string
	Updated string `json:"updated_at"`
	People  []person
	Links   struct {
		Lines string
		Edit  string `json:"edit_title"`
	}
}
type line struct {
	ID                           int64
	Created                      time.Time `json:"created_at"`
	Type, Status, Content, Title string
	Creator                      person
	Original                     *struct {
		ID             int64
		Title, Excerpt string
	}
	Bucket struct {
		ID   int64
		Type string
	}
}
type post struct {
	Content  string `json:"content"`
	Original int64  `json:"original_id,omitempty"`
	UUID     string `json:"uuid"`
}

// The CLI owns OAuth and refresh. Keep bodies off argv and raw errors out of logs.
type request func(context.Context, string, *post, any) error

func cli(account int64) request {
	return func(ctx context.Context, path string, data *post, out any) error {
		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		method := "get"
		if data != nil {
			method = "post"
		}
		args := []string{"--profile", "beeper-pings", "--account", fmt.Sprint(account), "--json", "--quiet", "api", method, path}
		var input []byte
		if data != nil {
			input, _ = json.Marshal(data)
			args = append(args, "--data", "-")
		}
		cmd := exec.CommandContext(ctx, "basecamp", args...)
		cmd.Stdin = bytes.NewReader(input)
		result, err := cmd.Output()
		if err != nil {
			return errors.New("Basecamp request failed")
		}
		if json.Unmarshal(result, out) != nil {
			return errors.New("unexpected Basecamp response")
		}
		return nil
	}
}
func (c *connector) verify(ctx context.Context) error {
	var me person
	if err := c.call(ctx, "my/profile.json", nil, &me); err != nil {
		return err
	}
	if me.ID != c.me || c.me <= 0 || me.Kind == "Agent" {
		return errors.New("wrong Basecamp profile")
	}
	return nil
}
func (c *connector) pings(ctx context.Context) ([]ping, error) {
	if err := c.verify(ctx); err != nil {
		return nil, err
	}
	var result []ping
	if err := c.call(ctx, "circles.json", nil, &result); err != nil {
		return nil, err
	}
	return result, nil
}

var chatPath = regexp.MustCompile(`^chats/[1-9][0-9]*/lines\.json$`)

// Only accept the account-scoped link on an active Circle. Never follow arbitrary URLs.
func (p ping) path(account int64) (string, error) {
	root := fmt.Sprintf("https://3.basecampapi.com/%d/buckets/%d/", account, p.ID)
	path, ok := strings.CutPrefix(p.Links.Lines, root)
	if !ok || p.ID <= 0 || !chatPath.MatchString(path) {
		return "", errors.New("invalid private Ping link")
	}
	return fmt.Sprintf("buckets/%d/%s", p.ID, path), nil
}

func (l line) body(account, circle int64) string {
	text := l.Content
	if strings.Contains(l.Type, "RichText") || strings.HasPrefix(text, "<div>") || strings.HasPrefix(text, "<p>") {
		var buf strings.Builder
		tokens := html.NewTokenizer(strings.NewReader(text))
		for {
			kind := tokens.Next()
			if kind == html.ErrorToken {
				break
			}
			t := tokens.Token()
			if kind == html.TextToken {
				buf.WriteString(t.Data)
			}
			if (kind == html.StartTagToken && t.Data == "br") || (kind == html.EndTagToken && (t.Data == "p" || t.Data == "div" || t.Data == "li")) {
				buf.WriteByte('\n')
			}
		}
		text = buf.String()
	}
	text = strings.TrimSpace(text)
	if text == "" || strings.Contains(l.Type, "Upload") {
		text = fmt.Sprintf("%s\nhttps://3.basecamp.com/%d/circles/%d", strings.TrimSpace(l.Title), account, circle)
	}
	return strings.TrimSpace(text)
}
