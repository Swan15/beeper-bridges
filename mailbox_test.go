package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func TestMailboxCapabilities(t *testing.T) {
	c, _ := runtimeClient(t)
	ctx := t.Context()
	if caps := c.GetCapabilities(ctx, nil); caps.Archive || caps.ReadReceipts {
		t.Fatal("mailbox changes enabled by default")
	}
	text, _, _ := c.GetConfig()
	if !strings.Contains(text, "sync_read_archive: false") {
		t.Fatal("no opt-in for Gmail read and archive sync")
	}
	if err := yaml.Unmarshal([]byte("sync_read_archive: true\nallow_replies: true"), &c.cfg); err != nil {
		t.Fatal(err)
	}
	if caps := c.GetCapabilities(ctx, nil); !caps.Archive || !caps.ReadReceipts || caps.Reply != event.CapLevelFullySupported {
		t.Fatal("missing mailbox support")
	}
}

type testMarkers struct {
	read    id.EventID
	archive archiveMarker
	orders  map[id.EventID]int64
}

func (m *testMarkers) GetRoomAccountData(_ context.Context, _ id.RoomID, name string, out any) error {
	switch name {
	case "m.fully_read":
		out.(*event.FullyReadEventContent).EventID = m.read
	case "com.beeper.inbox.done":
		if m.archive == (archiveMarker{}) {
			return mautrix.MNotFound
		}
		*out.(*archiveMarker) = m.archive
	default:
		panic(name)
	}
	return nil
}
func (m *testMarkers) GetEvent(_ context.Context, room id.RoomID, e id.EventID) (*event.Event, error) {
	if _, ok := m.orders[e]; !ok {
		return nil, mautrix.MNotFound
	}
	return &event.Event{RoomID: room, ID: e, Unsigned: event.Unsigned{BeeperHSOrder: m.orders[e]}}, nil
}

func TestMailboxActions(t *testing.T) {
	ctx := t.Context()
	c, _ := runtimeClient(t)
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	db := c.login.Bridge.DB
	key := networkid.PortalKey{ID: "a0", Receiver: c.login.ID}
	room, err := db.Portal.GetByKey(ctx, key)
	if err != nil || room == nil {
		t.Fatal(err)
	}
	first, err := db.Message.GetFirstPartByID(ctx, c.login.ID, "a1")
	if err != nil || first == nil {
		t.Fatal(err)
	}
	for i, mid := range []networkid.MessageID{"a3", "a4", "self"} {
		row := &database.Message{ID: mid, Room: key, MXID: id.EventID("$" + mid), SenderID: first.SenderID, SenderMXID: first.SenderMXID, Timestamp: first.Timestamp.Add(time.Duration(i+1) * time.Second)}
		if mid == "self" {
			row.SenderID = networkid.UserID(c.login.ID)
		}
		if err = db.Message.Insert(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	writes := make(chan string, 12)
	account := "me@example.com"
	fail := false
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Path == "/profile" {
			fmt.Fprintf(w, `{"emailAddress":%q,"historyId":"42"}`, account)
			return
		}
		if r.Method != "POST" || r.URL.Path != "/messages/batchModify" {
			t.Error("unexpected request", r.URL)
			http.Error(w, "", 400)
			return
		}
		var body map[string][]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || len(body["removeLabelIds"]) != 1 || len(body["ids"]) == 0 {
			t.Error("unexpected update", body)
			http.Error(w, "", 400)
			return
		}
		if fail {
			http.Error(w, "", 503)
			return
		}
		writes <- body["removeLabelIds"][0] + " " + strings.Join(body["ids"], " ")
		w.WriteHeader(204)
	})
	mx := &testMarkers{read: "$a1", orders: map[id.EventID]int64{"$a1": 10, "$self": 15, "$a3": 20, "$picture": 22, "$a4": 30}}
	check := func(want ...string) {
		t.Helper()
		if err := c.syncRoom(ctx, mx, room, true); err != nil {
			t.Fatal(err)
		}
		var got []string
		for len(writes) > 0 {
			got = append(got, <-writes)
		}
		if !slices.Equal(got, want) {
			t.Fatal("got", got, "want", want)
		}
	}
	check()
	c.cfg.SyncReadArchive = true
	check() // Establish a baseline; don't read old messages.
	mx.read = "$picture"
	check("UNREAD a3")
	check()
	mx.archive = archiveMarker{Order: 22, Updated: 42}
	check("INBOX a1 a3")
	check()
	mx.archive = archiveMarker{}
	check()
	mx.read = "$a4"
	account = "wrong@example.com"
	if err := c.syncRoom(ctx, mx, room, true); err == nil || len(writes) > 0 {
		t.Fatal("accepted different account")
	}
	account = "me@example.com"
	fail = true
	if err := c.syncRoom(ctx, mx, room, true); err == nil {
		t.Fatal("failed update acknowledged")
	}
	fail = false
	check("UNREAD a4")
	mx.read = "$a1"
	check()
	mx.read = "$a4"
	check()
	mx.read = "$missing"
	mx.archive = archiveMarker{Order: 30}
	if err := c.syncRoom(ctx, mx, room, true); err == nil || len(writes) != 1 || <-writes != "INBOX a1 a3 a4" {
		t.Fatal("missing read event blocked archive")
	}
	mx.orders["$missing"] = 32
	check()
	c.cfg.Owner = "@stranger:example.org"
	mx.archive = archiveMarker{Order: 35}
	check()
}

func TestMailboxScope(t *testing.T) {
	t.Setenv("GOOGLE_CLIENT_ID", "test")
	t.Setenv("GOOGLE_CLIENT_SECRET", "test")
	cfg, err := oauthConfig(true, true)
	if err != nil || !slices.Equal(cfg.Scopes, []string{"https://www.googleapis.com/auth/gmail.modify"}) {
		t.Fatal("wrong scope")
	}
	if err := (gmail{}).removeLabel(t.Context(), []string{"a1"}, "TRASH"); err == nil {
		t.Fatal("arbitrary label changes allowed")
	}
}
