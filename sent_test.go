package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
)

const sentReply = `{"id":"s1","threadId":"a0","internalDate":"1700000010000","labelIds":["SENT"],"payload":{"mimeType":"text/plain","headers":[{"name":"From","value":"Me <me@example.com>"},{"name":"To","value":"Sam <sam@example.org>"},{"name":"Message-ID","value":"<reply@example.com>"},{"name":"In-Reply-To","value":"<one@example.org>"}],"body":{"data":"WWVzIQ=="}}}`

func TestGmailSentReply(t *testing.T) {
	c, matrix := runtimeClient(t)
	ctx := t.Context()
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected Gmail write")
		}
		switch r.URL.Path {
		case "/history":
			if r.URL.Query().Get("labelId") == "INBOX" {
				fmt.Fprint(w, `{"historyId":"43"}`)
				return
			}
			fmt.Fprint(w, `{"history":[{"messagesAdded":[{"message":{"id":"s1","threadId":"a0","labelIds":["SENT"]}}]}],"historyId":"43"}`)
		case "/messages/s1":
			fmt.Fprint(w, sentReply)
		default:
			t.Error(r.URL)
		}
	})
	for i := 0; i < 2; i++ {
		c.login.Metadata.(*checkpoint).History = "42"
		if err := c.sync(ctx); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(matrix.sends, []networkid.MessageID{"a1", "a2", "s1"}) || len(matrix.rooms) != 2 {
			t.Fatal("missing or duplicate Gmail reply", matrix.sends)
		}
	}
	db := c.login.Bridge.DB
	row, err := db.Message.GetFirstPartByID(ctx, c.login.ID, "s1")
	if err != nil || row == nil || row.Room.ID != "a0" || row.SenderID != networkid.UserID(c.login.ID) || row.ReplyTo.MessageID != "a1" {
		t.Fatal("wrong author, room or parent", err)
	}
	room, err := db.Portal.GetByKey(ctx, row.Room)
	if err != nil || room.RoomType != database.RoomTypeDM || !strings.HasPrefix(room.Name, "Sam ·") {
		t.Fatal("changed original DM", err)
	}
}

func TestUpgradeSentWindow(t *testing.T) {
	c, matrix := runtimeClient(t)
	ctx := t.Context()
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	cp := c.login.Metadata.(*checkpoint)
	cp.SentSynced = false
	db := c.login.Bridge.DB
	room := networkid.PortalKey{ID: "a0", Receiver: c.login.ID}
	// A previous reply handled by Beeper has already been persisted.
	if err := db.Message.Insert(ctx, &database.Message{Room: room, ID: "echo", SenderID: networkid.UserID(c.login.ID), SenderMXID: c.login.UserMXID, MXID: "$owner", Timestamp: time.Unix(1700000002, 0)}); err != nil {
		t.Fatal(err)
	}
	var lists atomic.Int32
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Error("unexpected Gmail write")
		}
		switch r.URL.Path {
		case "/history":
			fmt.Fprint(w, `{"historyId":"42"}`)
		case "/messages":
			lists.Add(1)
			if r.URL.Query().Get("labelIds") != "SENT" || r.URL.Query().Get("maxResults") != "20" {
				t.Error("unbounded recovery")
			}
			fmt.Fprint(w, `{"messages":[{"id":"s1"},{"id":"echo"},{"id":"other"},{"id":"old"},{"id":"draft"}]}`)
		case "/messages/s1":
			fmt.Fprint(w, sentReply)
		case "/messages/echo":
			fmt.Fprint(w, strings.NewReplacer("s1", "echo", "reply@", "echo@").Replace(sentReply))
		case "/messages/other":
			fmt.Fprint(w, strings.NewReplacer("s1", "other", "a0", "unknown").Replace(sentReply))
		case "/messages/old":
			fmt.Fprint(w, strings.NewReplacer("s1", "old", "1700000010000", "1600000010000").Replace(sentReply))
		case "/messages/draft":
			fmt.Fprint(w, strings.NewReplacer("s1", "draft", `"SENT"`, `"SENT","DRAFT"`).Replace(sentReply))
		default:
			t.Error(r.URL)
		}
	})
	for i := 0; i < 2; i++ {
		if err := c.sync(ctx); err != nil {
			t.Fatal(err)
		}
	}
	saved, err := db.UserLogin.GetByID(ctx, c.login.ID)
	if err != nil || !saved.Metadata.(*checkpoint).SentSynced || lists.Load() != 1 || len(matrix.rooms) != 2 || !slices.Equal(matrix.sends, []networkid.MessageID{"a1", "a2", "s1"}) {
		t.Fatal("unexpected recovery", err, matrix.sends, lists.Load())
	}
	e := incomingEmail{}
	e.PortalKey = room
	if db.KV.Get(ctx, e.reference("<echo@example.com>")) != "echo" {
		t.Fatal("lost reply link to Beeper message")
	}
}

func TestSentReplyFilter(t *testing.T) {
	for _, input := range []string{
		strings.Replace(sentReply, "me@example.com", "other@example.com", 1),
		strings.Replace(sentReply, "In-Reply-To", "X-Other", 1),
		strings.Replace(sentReply, `"headers":[`, `"headers":[{"name":"Auto-Submitted","value":"auto-replied"},`, 1),
		strings.Replace(sentReply, `"headers":[`, `"headers":[{"name":"Precedence","value":"auto_reply"},`, 1),
		strings.Replace(sentReply, `"headers":[`, `"headers":[{"name":"From","value":"me@example.com"},`, 1),
	} {
		var m message
		if err := json.Unmarshal([]byte(input), &m); err != nil {
			t.Fatal(err)
		}
		if m.sentReply("me@example.com") {
			t.Fatal("accepted unrelated or automatic email")
		}
	}
}

func TestSentText(t *testing.T) {
	base := "Yes!\n\nOn Friday, Sam wrote:\n> Coming?\n> Tomorrow?"
	for input, want := range map[string]string{base: "Yes!", base + "\nMore here": base + "\nMore here"} {
		m := message{Payload: part{MimeType: "text/plain", Body: partBody{Data: base64.RawURLEncoding.EncodeToString([]byte(input))}}}
		if got := m.sentContent("", "me@example.com").Body; got != want {
			t.Fatal("lost reply or retained quoted history", got)
		}
	}
}

func TestRecoveryLinksAcrossDirections(t *testing.T) {
	c, matrix := runtimeClient(t)
	ctx := t.Context()
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/profile":
			fmt.Fprint(w, profileJSON)
		case "/messages":
			if r.URL.Query().Get("labelIds") == "INBOX" {
				fmt.Fprint(w, `{"messages":[{"id":"a3"},{"id":"a1"}]}`)
			} else {
				fmt.Fprint(w, `{"messages":[{"id":"s1"}]}`)
			}
		case "/messages/a1":
			fmt.Fprint(w, sample)
		case "/messages/s1":
			fmt.Fprint(w, strings.NewReplacer("In-Reply-To", "References", "<one@example.org>", "<one@example.org> <missing@example.org>").Replace(sentReply))
		case "/messages/a3":
			fmt.Fprint(w, strings.NewReplacer("a1", "a3", "1700000000000", "1700000020000", "<one@example.org>", "<three@example.org>", `"headers":[`, `"headers":[{"name":"In-Reply-To","value":" <reply@example.com> "},`).Replace(sample))
		default:
			t.Error(r.URL)
		}
	})
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(matrix.sends, []networkid.MessageID{"a1", "s1", "a3"}) {
		t.Fatal(matrix.sends)
	}
	for child, parent := range map[networkid.MessageID]networkid.MessageID{"s1": "a1", "a3": "s1"} {
		row, err := c.login.Bridge.DB.Message.GetFirstPartByID(ctx, c.login.ID, child)
		if err != nil || row == nil || row.ReplyTo.MessageID != parent {
			t.Fatal("wrong reply link", child, err)
		}
	}
}
