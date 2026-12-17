package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/dbutil"
	"maunium.net/go/mautrix"
	b "maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// Keep real bridgev2 portal dispatch, duplicate detection and SQLite persistence.
// Only the homeserver and Gmail endpoints are replaced.
type localMatrix struct {
	b.MatrixConnector
	bot     *localIntent
	rooms   []*mautrix.ReqCreateRoom
	sends   []networkid.MessageID
	edits   []id.EventID
	uploads []id.RoomID
	images  []*event.MessageEventContent
	fail    error
}
type localIntent struct {
	b.MatrixAPI
	mxid   id.UserID
	matrix *localMatrix
}

func (m *localMatrix) Init(*b.Bridge)         {}
func (m *localMatrix) BotIntent() b.MatrixAPI { return m.bot }
func (m *localMatrix) GetCapabilities() *b.MatrixCapabilities {
	return &b.MatrixCapabilities{AutoJoinInvites: true}
}
func (m *localMatrix) NewUserIntent(context.Context, id.UserID, string) (b.MatrixAPI, string, error) {
	return nil, "", nil
}
func (m *localMatrix) GhostIntent(u networkid.UserID) b.MatrixAPI {
	return &localIntent{mxid: m.FormatGhostMXID(u), matrix: m}
}
func (m *localMatrix) FormatGhostMXID(u networkid.UserID) id.UserID {
	return id.UserID("@" + string(u) + ":test.local")
}
func (m *localMatrix) ServerName() string                           { return "test.local" }
func (i *localIntent) GetMXID() id.UserID                           { return i.mxid }
func (i *localIntent) IsDoublePuppet() bool                         { return false }
func (i *localIntent) SetDisplayName(context.Context, string) error { return nil }
func (i *localIntent) CreateRoom(_ context.Context, req *mautrix.ReqCreateRoom) (id.RoomID, error) {
	i.matrix.rooms = append(i.matrix.rooms, req)
	return id.RoomID(fmt.Sprintf("!room%d:test.local", len(i.matrix.rooms))), nil
}
func (i *localIntent) SendMessage(_ context.Context, _ id.RoomID, _ event.Type, content *event.Content, extra *b.MatrixSendExtra) (*mautrix.RespSendEvent, error) {
	m := i.matrix
	msg := extra.MessageMeta.ID
	if body, ok := content.Parsed.(*event.MessageEventContent); ok && body.NewContent != nil && body.RelatesTo != nil && body.RelatesTo.Type == event.RelReplace {
		m.edits = append(m.edits, body.RelatesTo.EventID)
	}
	if body, ok := content.Parsed.(*event.MessageEventContent); ok && body.MsgType == event.MsgImage {
		m.images = append(m.images, body)
	}
	m.sends = append(m.sends, msg)
	if msg == "a1" && m.fail != nil {
		return nil, m.fail
	}
	return &mautrix.RespSendEvent{EventID: id.EventID("$" + string(msg) + string(extra.MessageMeta.PartID))}, nil
}
func runtimeBridge(t *testing.T) (*b.Bridge, *connector, *localMatrix) {
	t.Helper()
	g := mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/profile":
			fmt.Fprint(w, profileJSON)
		case "/messages":
			fmt.Fprint(w, `{"messages":[{"id":"a2"},{"id":"a1"}]}`)
		case "/messages/a1":
			fmt.Fprint(w, sample)
		case "/messages/a2":
			fmt.Fprint(w, strings.NewReplacer("a1", "a2", "a0", "b0").Replace(sample))
		default:
			t.Error(r.URL)
			http.Error(w, "unexpected request", 400)
		}
	})
	db, err := dbutil.NewWithDialect(":memory:?_foreign_keys=on", "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	db.RawDB.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	m := &localMatrix{}
	m.bot = &localIntent{mxid: "@bot:test.local", matrix: m}
	net := testClient(g).connector
	br := b.NewBridge("", db, zerolog.New(zerolog.NewTestWriter(t)), nil, m, net, func(*b.Bridge) b.CommandProcessor { return nil })
	ctx := t.Context()
	br.BackgroundCtx = ctx
	if err = br.DB.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	return br, net, m
}
func runtimeClient(t *testing.T) (*client, *localMatrix) {
	br, net, m := runtimeBridge(t)
	ctx := t.Context()
	u, err := br.GetUserByMXID(ctx, net.cfg.Owner)
	if err != nil {
		t.Fatal(err)
	}
	login, err := u.NewLogin(ctx, &database.UserLogin{ID: accountID("me@example.com"), RemoteName: "me@example.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.BridgeState.Destroy)
	return login.Client.(*client), m
}

func TestIgnoredRoomDoesNotBlockOtherThreads(t *testing.T) {
	c, m := runtimeClient(t)
	m.fail = mautrix.MForbidden
	if err := c.sync(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.sends, []networkid.MessageID{"a1", "a1", "a1", "a2"}) || len(m.rooms) != 2 {
		t.Fatal(m.sends, len(m.rooms))
	}
	if !slices.Contains(m.rooms[1].Invite, c.cfg.Owner) {
		t.Fatal("owner was not invited")
	}
	saved, err := c.login.Bridge.DB.UserLogin.GetByID(t.Context(), c.login.ID)
	if err != nil || saved.Metadata.(*checkpoint).History != "42" {
		t.Fatal(saved, err)
	}
}

func TestTransientFailureAndReplay(t *testing.T) {
	c, m := runtimeClient(t)
	ctx := t.Context()
	m.fail = errors.New("offline")
	if c.sync(ctx) == nil || c.login.Metadata.(*checkpoint).History != "" {
		t.Fatal("advanced after transient error")
	}
	m.fail = nil
	db := c.login.Bridge.DB
	if _, err := db.Exec(ctx, "CREATE TRIGGER fail_checkpoint BEFORE UPDATE ON user_login BEGIN SELECT RAISE(FAIL,'test fault'); END"); err != nil {
		t.Fatal(err)
	}
	if err := c.sync(ctx); err == nil || !strings.Contains(err.Error(), "test fault") || c.login.Metadata.(*checkpoint).History != "" {
		t.Fatalf("failed checkpoint not rolled back: %v", err)
	}
	if _, err := db.Exec(ctx, "DROP TRIGGER fail_checkpoint"); err != nil {
		t.Fatal(err)
	}
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(m.sends, []networkid.MessageID{"a1", "a1", "a2"}) || c.login.Metadata.(*checkpoint).History != "42" {
		t.Fatal("replay duplicated messages or lost checkpoint", m.sends)
	}
}

func TestSingleLoginAndCapabilities(t *testing.T) {
	c, _ := runtimeClient(t)
	ctx := t.Context()
	login, err := c.CreateLogin(ctx, c.login.User, "gmail")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = login.Start(ctx); err == nil || !strings.Contains(err.Error(), "one Gmail account") {
		t.Fatalf("second login allowed: %v", err)
	}
	br := c.login.Bridge
	br.PostStart(ctx)
	if err = c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, true, false} {
		c.cfg.AllowReplies = enabled
		br.PostStart(ctx)
		rooms, err := br.DB.Portal.GetAllWithMXID(ctx)
		if err != nil || len(rooms) != 2 {
			t.Fatal("missing rooms", err)
		}
		want := "gmail.readonly"
		if enabled {
			want = "gmail.reply"
		}
		for _, room := range rooms {
			if room.CapState.ID != want {
				t.Fatalf("room %s has %s, want %s", room.ID, room.CapState.ID, want)
			}
		}
	}
}

func TestLocalConsent(t *testing.T) {
	codes := make(chan string, 1)
	handler := callbackHandler("expected", codes)
	for _, state := range []string{"wrong", "expected"} {
		req := httptest.NewRequest("GET", "/callback?state="+state+"&code=example", nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if state == "wrong" && (rec.Code != 400 || len(codes) != 0) {
			t.Fatal("accepted wrong callback state")
		}
	}
	if len(codes) != 1 || <-codes != "example" {
		t.Fatal("valid callback rejected")
	}
	isolateSession(t)
	t.Setenv("GOOGLE_CLIENT_ID", "test")
	t.Setenv("GOOGLE_CLIENT_SECRET", "test")
	if err := saveRefreshToken("example"); err != nil {
		t.Fatal(err)
	}
	path, err := tokenPath()
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("unsafe session permissions", err)
	}
	if _, err = openGmail(t.Context(), false, false); err != nil {
		t.Fatal(err)
	}
}

func TestDisconnectBound(t *testing.T) {
	c := testClient(gmail{})
	c.cancel = func() {}
	c.done = make(chan struct{})
	c.connected.Store(true)
	stopped := make(chan struct{})
	go func() { c.Disconnect(); close(stopped) }()
	select {
	case <-stopped:
		if c.IsLoggedIn() {
			t.Fatal("still connected")
		}
	case <-time.After(4 * time.Second):
		t.Error("disconnect hung on a blocked request")
	}
	close(c.done)
}

func (m *localMatrix) GenerateDeterministicRoomID(k networkid.PortalKey) id.RoomID {
	return id.RoomID("!" + string(k.ID) + ":test.local")
}

func (i *localIntent) EnsureInvited(context.Context, id.RoomID, id.UserID) error { return nil }
func (i *localIntent) EnsureJoined(context.Context, id.RoomID, ...b.EnsureJoinedParams) error {
	return nil
}
func (i *localIntent) SendState(context.Context, id.RoomID, event.Type, string, *event.Content, time.Time) (*mautrix.RespSendEvent, error) {
	return &mautrix.RespSendEvent{EventID: "$state"}, nil
}
func (m *localMatrix) GetPowerLevels(context.Context, id.RoomID) (*event.PowerLevelsEventContent, error) {
	return &event.PowerLevelsEventContent{Users: map[id.UserID]int{m.bot.mxid: 100}}, nil
}
func (m *localMatrix) GetMembers(context.Context, id.RoomID) (map[id.UserID]*event.MemberEventContent, error) {
	return map[id.UserID]*event.MemberEventContent{"@owner:beeper.com": {Membership: event.MembershipJoin}}, nil
}

func TestGroupConversation(t *testing.T) {
	c, m := runtimeClient(t)
	ctx := t.Context()
	c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/profile":
			fmt.Fprint(w, profileJSON)
		case "/messages":
			fmt.Fprint(w, `{"messages":[{"id":"a2"},{"id":"a1"}]}`)
		case "/messages/a1":
			fmt.Fprint(w, sample)
		case "/messages/a2":
			fmt.Fprint(w, strings.NewReplacer("a1", "a2", "Sam", "Ann", "sam@", "ann@").Replace(sample))
		default:
			t.Error(r.URL)
		}
	})
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	key := networkid.PortalKey{ID: "a0", Receiver: c.login.ID}
	room, err := c.login.Bridge.GetPortalByKey(ctx, key)
	if err != nil || len(m.rooms) != 1 || room.RoomType != database.RoomTypeGroupDM {
		t.Fatal("expected one group conversation", err)
	}
	e := incomingEmail{}
	e.PortalKey = key
	if target := c.login.Bridge.DB.KV.Get(ctx, e.reference("<one@example.org>")); target != "a1" {
		t.Fatal("lost first message with duplicate RFC ID", target)
	}
	room.Name = "Weekend plans"
	var incoming message
	if err = json.Unmarshal([]byte(sample), &incoming); err != nil {
		t.Fatal(err)
	}
	c.incoming(incoming).addParticipant(ctx, room)
	if room.Name != "Weekend plans" {
		t.Fatal("custom group name lost")
	}
}

func TestSendRejection(t *testing.T) {
	for _, code := range []int{400, 403, 404, 408, 500} {
		g := mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/messages/a1" {
				fmt.Fprint(w, sample)
				return
			}
			w.WriteHeader(code)
		})
		_, err := g.reply(t.Context(), settings{}, "me@example.com", "a0", "a1", "reply")
		if code == 408 || code >= 500 {
			if err == nil || !strings.Contains(err.Error(), "uncertain") {
				t.Fatal(code, err)
			}
		} else if !errors.Is(err, apiError(code)) {
			t.Fatal(code, err)
		}
	}
}

func TestReformatOneReceivedEvent(t *testing.T) {
	c, matrix := runtimeClient(t)
	ctx := t.Context()
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.reformat(ctx, "$absent"); err == nil {
		t.Fatal("accepted missing target")
	}
	c.maintenance = "reformat"
	if err := c.reformatOne(c.login.Bridge, "$a1"); err != nil {
		t.Fatal(err)
	}
	if len(matrix.rooms) != 2 || !slices.Equal(matrix.sends, []networkid.MessageID{"a1", "a2", "a1"}) ||
		!slices.Equal(matrix.edits, []id.EventID{"$a1"}) || c.login.Metadata.(*checkpoint).History != "42" {
		t.Fatal(matrix.sends, matrix.edits, len(matrix.rooms))
	}
	if err := c.reformat(ctx, "$a1"); err == nil || len(matrix.sends) != 3 {
		t.Fatal("replayed edit")
	}
}

func TestReformatRejectsWrongIdentity(t *testing.T) {
	c, matrix := runtimeClient(t)
	ctx := t.Context()
	if err := c.sync(ctx); err != nil {
		t.Fatal(err)
	}
	for _, replacement := range []string{
		strings.Replace(sample, "sam@example.org", "other@example.org", 1),
		strings.Replace(sample, "a0", "b0", 1),
		strings.Replace(sample, "INBOX", "SENT", 1),
	} {
		c.gmail = mockGmail(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Error("unexpected Gmail write")
			}
			if r.URL.Path == "/profile" {
				fmt.Fprint(w, profileJSON)
				return
			}
			fmt.Fprint(w, replacement)
		})
		if err := c.reformat(ctx, "$a1"); err == nil || len(matrix.sends) != 2 {
			t.Fatal("wrong sender, thread or sent message accepted")
		}
	}
}
