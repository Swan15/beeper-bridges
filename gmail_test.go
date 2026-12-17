package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	b "maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
)

const sample = `{"id":"a1","threadId":"a0","internalDate":"1700000000000","labelIds":["INBOX"],"payload":{"mimeType":"multipart/mixed","headers":[{"name":"From","value":"Sam <sam@example.org>"},{"name":"Subject","value":"Lunch?"},{"name":"Message-ID","value":"<one@example.org>"}],"parts":[{"mimeType":"text/plain","filename":"hidden.txt","body":{"data":"aGlkZGVu"}},{"mimeType":"multipart/alternative","parts":[{"mimeType":"text/plain","body":{"data":"SGVsbG8="}}]}]}}`
const profileJSON = `{"emailAddress":"me@example.com","historyId":"42"}`

func mockGmail(t *testing.T, fn http.HandlerFunc) gmail {
	s := httptest.NewServer(fn)
	t.Cleanup(s.Close)
	return gmail{http: s.Client(), base: s.URL + "/"}
}
func testClient(g gmail) *client {
	return &client{connector: &connector{gmail: g, cfg: settings{Owner: "@owner:beeper.com"}}, login: &b.UserLogin{UserLogin: &database.UserLogin{ID: accountID("me@example.com"), RemoteName: "me@example.com"}}}
}

func TestPortal(t *testing.T) {
	c := testClient(gmail{})
	var m message
	if err := json.Unmarshal([]byte(sample), &m); err != nil {
		t.Fatal(err)
	}
	e := c.incoming(m)
	info, err := e.GetChatInfo(t.Context(), nil)
	if err != nil || *info.Name != "Sam · Lunch?" || !info.Members.MemberMap[networkid.UserID(c.login.ID)].IsFromMe || len(info.Members.MemberMap) != 2 {
		t.Fatalf("bad room: %+v", info)
	}
	body := e.Data.Parts[0].Content.Body
	if !strings.Contains(body, "Hello") || strings.Contains(body, "hidden") || !strings.Contains(body, "#all/a0") || e.Timestamp.Unix() != 1700000000 {
		t.Fatal(body)
	}
	m.ID = "a2"
	if other := c.incoming(m); e.PortalKey != other.PortalKey || e.ID == other.ID {
		t.Fatal("wrong thread or duplicate message key")
	}
	m.Payload = part{MimeType: "text/html"}
	m.Snippet = "Tea &amp; toast"
	if !strings.Contains(m.chatContent("", "Sam").Body, "Tea & toast\n[Preview only]") {
		t.Fatal(m.chatContent("", "Sam").Body)
	}
}

func TestInitialAndExpiredHistory(t *testing.T) {
	g := mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/history":
			w.WriteHeader(404)
		case "/profile":
			fmt.Fprint(w, profileJSON)
		case "/messages":
			if r.URL.Query().Get("labelIds") == "SENT" {
				fmt.Fprint(w, "{}")
				return
			}
			if r.URL.Query().Get("maxResults") != "20" || r.URL.Query().Get("labelIds") != "INBOX" {
				t.Error(r.URL)
			}
			fmt.Fprint(w, `{"messages":[{"id":"a2"},{"id":"a1"}]}`)
		case "/messages/a1", "/messages/a2":
			fmt.Fprint(w, strings.Replace(sample, "a1", strings.TrimPrefix(r.URL.Path, "/messages/"), 1))
		default:
			t.Error(r.URL)
		}
	})
	for _, cursor := range []string{"", "expired"} {
		var got []string
		next, err := g.syncMail(t.Context(), "me@example.com", cursor, false, func(m message) error { got = append(got, m.ID); return nil })
		if err != nil || next != "42" || !slices.Equal(got, []string{"a1", "a2"}) {
			t.Fatal(got, next, err)
		}
	}
	if _, err := g.syncMail(t.Context(), "someone@example.com", "", false, nil); err == nil {
		t.Fatal("accepted another account")
	}
}

func TestHistoryPagesAndFailedDelivery(t *testing.T) {
	g := mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/history":
			q := r.URL.Query()
			if q.Get("startHistoryId") != "42" || q.Has("labelId") || !slices.Equal(q["historyTypes"], []string{"messageAdded", "labelAdded"}) {
				t.Error(r.URL)
			}
			if q.Get("pageToken") == "" {
				fmt.Fprint(w, `{"history":[{"messagesAdded":[{"message":{"id":"a1"}}]}],"nextPageToken":"next"}`)
			} else {
				fmt.Fprint(w, `{"history":[{"messagesAdded":[{"message":{"id":"a1"}},{"message":{"id":"sent"}},{"message":{"id":"gone"}}]}],"historyId":"48"}`)
			}
		case "/messages/a1":
			fmt.Fprint(w, sample)
		case "/messages/sent":
			fmt.Fprint(w, `{"id":"sent","threadId":"a0","labelIds":["SENT","INBOX"]}`)
		case "/messages/gone":
			w.WriteHeader(404)
		default:
			t.Error(r.URL)
		}
	})
	next, err := g.syncMail(t.Context(), "me@example.com", "42", false, func(message) error { return errors.New("offline") })
	if err == nil || next != "" {
		t.Fatal("advanced past failed delivery")
	}
	count := 0
	next, err = g.syncMail(t.Context(), "me@example.com", "42", false, func(message) error { count++; return nil })
	if err != nil || next != "48" || count != 1 {
		t.Fatal(next, err, count)
	}
}

func TestReply(t *testing.T) {
	g := mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/profile":
			fmt.Fprint(w, profileJSON)
		case "/messages/a1":
			fmt.Fprint(w, sample)
		case "/messages/send":
			var data struct{ ThreadID, Raw string }
			if err := json.NewDecoder(r.Body).Decode(&data); err != nil {
				t.Error(err)
				return
			}
			if r.Method != "POST" || data.ThreadID != "a0" {
				t.Error(r.Method, data.ThreadID)
			}
			raw, err := base64.RawURLEncoding.DecodeString(data.Raw)
			if err != nil {
				t.Error(err)
				return
			}
			email, err := mail.ReadMessage(strings.NewReader(string(raw)))
			if err != nil {
				t.Error(err)
				return
			}
			body, err := io.ReadAll(quotedprintable.NewReader(email.Body))
			sender, parseErr := mail.ParseAddress(email.Header.Get("From"))
			if parseErr != nil || sender.Name != "Renée Example" || sender.Address != "me@example.com" {
				t.Errorf("wrong sender: %s", email.Header.Get("From"))
			}
			if err != nil || string(body) != "Yes ☕\r\n\r\nRenée Example\r\nExample Co" || email.Header.Get("To") != "<sam@example.org>" || email.Header.Get("Subject") != "Lunch?" || email.Header.Get("In-Reply-To") != "<one@example.org>" || email.Header.Get("References") != "<one@example.org>" {
				t.Error("incorrect reply", email.Header, string(body))
			}
			fmt.Fprint(w, `{"id":"a3"}`)
		default:
			t.Error(r.URL)
		}
	})
	c := testClient(g)
	ctx := t.Context()
	if _, err := c.HandleMatrixMessage(ctx, nil); err == nil {
		t.Fatal("read-only mode allowed send")
	}
	app := mxmain.BridgeMain{Connector: c.connector, ConfigPath: filepath.Join(t.TempDir(), "config.yaml")}
	if err := os.WriteFile(app.ConfigPath, []byte(`network:
    owner: '@owner:beeper.com'
    allow_replies: true
    sender_name: Renée Example
    signature: |
        Renée Example
        Example Co
`), 0600); err != nil {
		t.Fatal(err)
	}
	app.LoadConfig()
	key := networkid.PortalKey{ID: "a0", Receiver: c.login.ID}
	msg := &b.MatrixMessage{}
	msg.Event = &event.Event{Sender: c.cfg.Owner}
	msg.Portal = &b.Portal{Portal: &database.Portal{PortalKey: key}}
	msg.Content = &event.MessageEventContent{MsgType: event.MsgText, Body: "Yes ☕"}
	if _, err := c.HandleMatrixMessage(ctx, msg); err == nil {
		t.Fatal("sent without selecting a parent")
	}
	msg.ReplyTo = &database.Message{ID: "a1", SenderID: networkid.UserID("person_" + accountID("sam@example.org")), Room: key}
	msg.Event.Sender = "@other:beeper.com"
	if _, err := c.HandleMatrixMessage(ctx, msg); err == nil {
		t.Fatal("sent for other user")
	}
	msg.Event.Sender = c.cfg.Owner
	resp, err := c.HandleMatrixMessage(ctx, msg)
	if err != nil || resp.DB.ID != "a3" {
		t.Fatal(err)
	}
	if _, err := g.reply(ctx, c.cfg, c.login.RemoteName, "different", "a1", "oops"); err == nil {
		t.Fatal("cross-thread send")
	}
}

func sampleReply(t *testing.T, cfg settings, text string) *mail.Message {
	t.Helper()
	var parent message
	if err := json.Unmarshal([]byte(sample), &parent); err != nil {
		t.Fatal(err)
	}
	raw, err := cfg.replyBytes("me@example.com", parent, text)
	if err != nil {
		t.Fatal(err)
	}
	email, err := mail.ReadMessage(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	return email
}

func TestFormattedSignature(t *testing.T) {
	cfg := settings{SenderName: "Example, Pat", Signature: "Pat\nExample Co", SignatureHTML: "<b>Pat</b><br>Example Co"}
	email := sampleReply(t, cfg, "A & B\r\n  <hello>")
	from, err := email.Header.AddressList("From")
	if err != nil || len(from) != 1 || from[0].Name != cfg.SenderName || from[0].Address != "me@example.com" {
		t.Fatal("invalid sender", from, err)
	}
	kind, params, err := mime.ParseMediaType(email.Header.Get("Content-Type"))
	if err != nil || kind != "multipart/alternative" {
		t.Fatal(kind, err)
	}
	reader := multipart.NewReader(email.Body, params["boundary"])
	for _, want := range []struct{ kind, body string }{
		{"text/plain", "A & B\r\n  <hello>\r\n\r\nPat\r\nExample Co"},
		{"text/html", `<div style="white-space:pre-wrap">A &amp; B<br>  &lt;hello&gt;</div><br>` + cfg.SignatureHTML},
	} {
		part, err := reader.NextPart()
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(part)
		if err != nil || part.Header.Get("Content-Type") != want.kind+"; charset=UTF-8" || string(body) != want.body {
			t.Fatal(part.Header, string(body), err)
		}
	}
	if _, err := reader.NextPart(); err != io.EOF {
		t.Fatal("unexpected extra part or missing closing boundary", err)
	}
}

func TestReplyDefaultsAndSafety(t *testing.T) {
	var parent message
	if err := json.Unmarshal([]byte(sample), &parent); err != nil {
		t.Fatal(err)
	}
	for _, cfg := range []settings{{SenderName: "Pat\r\nBcc: eve@example.com"}, {SignatureHTML: "<b>Pat</b>"}} {
		if _, err := cfg.replyBytes("me@example.com", parent, "Hi"); err == nil {
			t.Fatal("accepted unsafe or incomplete settings")
		}
	}
	for _, cfg := range []settings{{}, {Signature: "Pat\nExample Co", SignatureHTML: "<b>Pat</b><br>Example Co"}} {
		email := sampleReply(t, cfg, "Hi\n\nPat\nExample Co")
		body, err := io.ReadAll(quotedprintable.NewReader(email.Body))
		if err != nil || email.Header.Get("From") != "me@example.com" || string(body) != "Hi\r\n\r\nPat\r\nExample Co" {
			t.Fatal("unexpected sender or duplicate signature", string(body), err)
		}
	}
}

func TestUnsafeHeaders(t *testing.T) {
	for _, header := range []string{`{"name":"Reply-To","value":"other@example.com"}`, `{"name":"Subject","value":"Hi\r\nBcc: other@example.com"}`, `{"name":"Message-ID","value":"<one@example.org>\nBcc: leak"}`} {
		var m message
		if err := json.Unmarshal([]byte(strings.Replace(sample, `"headers":[`, `"headers":[`+header+",", 1)), &m); err != nil {
			t.Fatal(err)
		}
		if _, err := (settings{}).replyBytes("me@example.com", m, "no"); err == nil {
			t.Fatal(header)
		}
	}
}

func TestPermissions(t *testing.T) {
	c := testClient(gmail{})
	stranger := &b.User{User: &database.User{MXID: "@other:beeper.com"}}
	if _, err := c.CreateLogin(context.Background(), stranger, "gmail"); err == nil {
		t.Fatal("allowed other user")
	}
	t.Setenv("GOOGLE_CLIENT_ID", "test")
	t.Setenv("GOOGLE_CLIENT_SECRET", "test")
	cfg, err := oauthConfig(false, false)
	if err != nil || !slices.Equal(cfg.Scopes, []string{"https://www.googleapis.com/auth/gmail.readonly"}) {
		t.Fatal("unexpected scope")
	}
}

func TestPeople(t *testing.T) {
	c := testClient(gmail{})
	var m message
	if err := json.Unmarshal([]byte(sample), &m); err != nil {
		t.Fatal(err)
	}
	first := c.incoming(m)
	if first == nil || first.author.Name != "Sam" {
		t.Fatal("missing unknown sender")
	}
	m.ThreadID = "a2"
	m.Payload.Headers[0].Value = "Samuel <SAM@example.org>"
	other := c.incoming(m)
	if other.PortalKey == first.PortalKey || other.Sender != first.Sender || first.reference("one") == other.reference("one") {
		t.Fatal("identity or threading mismatch")
	}
	m.Payload.Headers[0].Value = "Sam <other@example.org>"
	third := c.incoming(m)
	group, err := third.GetChatInfo(t.Context(), &b.Portal{Portal: &database.Portal{OtherUserID: first.Sender.Sender, RoomType: database.RoomTypeDM}})
	if err != nil || *group.Type != database.RoomTypeGroupDM || group.Members.IsFull || group.Members.OtherUserID != "" {
		t.Fatal("second sender should extend the existing DM")
	}
	if third.Sender == first.Sender {
		t.Fatal("different people share a display name")
	}
	m.Payload.Headers[0].Value = "Sam <sam@example.org>"
	for _, label := range []string{"CATEGORY_PROMOTIONS", "CATEGORY_UPDATES", "CATEGORY_SOCIAL", "CATEGORY_FORUMS", "SPAM", "DRAFT", "TRASH"} {
		m.LabelIDs = []string{"INBOX", label}
		if c.incoming(m) != nil {
			t.Errorf("accepted %s", label)
		}
	}
	m.LabelIDs = []string{"INBOX", "CATEGORY_PERSONAL"}
	if c.incoming(m) == nil {
		t.Fatal("unexpected personal mail rejection")
	}
	for name, value := range map[string]string{"List-Unsubscribe": "<mailto:stop@example.org>", "List-ID": "friends", "Auto-Submitted": "auto-generated", "Precedence": "bulk", "X-Autoreply": "yes", "From": "Another <another@example.org>", "Return-Path": "<>"} {
		n := m
		n.Payload.Headers = append(m.Payload.Headers, struct{ Name, Value string }{name, value})
		if c.incoming(n) != nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, from := range []string{"Me <me@example.com>", "Sam <no-reply@example.org>", "Sam <notify+notifications@example.org>", "broken-address", "do_not_reply@example.org", "alerts@example.org"} {
		m.Payload.Headers[0].Value = from
		if c.incoming(m) != nil {
			t.Errorf("accepted %s", from)
		}
	}
	m.Payload.Headers[0].Value = "sam@example.org"
	m.Payload.Headers[1].Value = "Out of office until Friday"
	if c.incoming(m) != nil {
		t.Fatal("accepted out-of-office mail")
	}
	m.Payload.Headers[1].Value = "Are you free?"
	c.cfg.ApprovedOnly = true
	if c.incoming(m) != nil {
		t.Fatal("ignored approval list")
	}
	c.cfg.ApprovedSenders = []string{"SAM@example.org"}
	if c.incoming(m) == nil {
		t.Fatal("approved sender missing")
	}
}

func TestBridgeConfig(t *testing.T) {
	c := &connector{}
	app := mxmain.BridgeMain{Connector: c, ConfigPath: filepath.Join(t.TempDir(), "config.yaml")}
	if err := os.WriteFile(app.ConfigPath, []byte("network:\n    owner: '@owner:beeper.com'\n    allow_replies: true\n    sync_read_archive: true\n    approved_only: false\n    approved_senders: ['sam@example.org']\n    sender_name: Pat\n    signature: Pat\n    signature_html: '<b>Pat</b>'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	app.LoadConfig()
	if c.cfg.Owner != "@owner:beeper.com" || !c.cfg.AllowReplies || !c.cfg.SyncReadArchive || c.cfg.ApprovedOnly || len(c.cfg.ApprovedSenders) != 1 || c.cfg.SenderName != "Pat" || c.cfg.Signature != "Pat" || c.cfg.SignatureHTML != "<b>Pat</b>" {
		t.Fatalf("settings lost: %+v", c.cfg)
	}
}
