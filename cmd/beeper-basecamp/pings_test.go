package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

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
// Only the homeserver and Basecamp endpoints are replaced.
type localMatrix struct {
	b.MatrixConnector
	members       map[id.UserID]*event.MemberEventContent
	membershipErr error
	bot           *localIntent
	rooms         []*mautrix.ReqCreateRoom
	sends         []networkid.MessageID
	fail          error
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
func (i *localIntent) SendMessage(_ context.Context, _ id.RoomID, _ event.Type, _ *event.Content, extra *b.MatrixSendExtra) (*mautrix.RespSendEvent, error) {
	m := i.matrix
	msg := extra.MessageMeta.ID
	m.sends = append(m.sends, msg)
	if msg == "12_101" && m.fail != nil {
		return nil, m.fail
	}
	return &mautrix.RespSendEvent{EventID: id.EventID("$" + string(msg) + string(extra.MessageMeta.PartID))}, nil
}

func fixture(t *testing.T, call request) (*client, *localMatrix) {
	db, err := dbutil.NewWithDialect(":memory:?_foreign_keys=on", "sqlite3")
	if err != nil {
		t.Fatal(err)
	}
	db.RawDB.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	m := &localMatrix{}
	m.bot = &localIntent{mxid: "@bot:test.local", matrix: m}
	net := &connector{account: 7, me: 9, call: call}
	net.cfg.Owner = "@me:test.local"
	br := b.NewBridge("", db, zerolog.New(zerolog.NewTestWriter(t)), nil, m, net, func(*b.Bridge) b.CommandProcessor { return nil })
	ctx := t.Context()
	br.BackgroundCtx = ctx
	if err = br.DB.Upgrade(ctx); err != nil {
		t.Fatal(err)
	}
	u, err := br.GetUserByMXID(ctx, net.cfg.Owner)
	if err != nil {
		t.Fatal(err)
	}
	login, err := u.NewLogin(ctx, &database.UserLogin{ID: net.identity(), RemoteName: "Basecamp"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(login.BridgeState.Destroy)
	login.Client.(*client).online.Store(true)
	return login.Client.(*client), m
}

const circles = `[{"id":12,"title":"Sam","people":[{"id":8,"name":"Sam"}],"links":{"lines":"https://3.basecampapi.com/7/buckets/12/chats/555/lines.json"}}]`
const path = "buckets/12/chats/555/lines.json"

func samplePing() ping {
	var ps []ping
	if err := json.Unmarshal([]byte(circles), &ps); err != nil {
		panic(err)
	}
	return ps[0]
}
func TestScope(t *testing.T) {
	p := samplePing()
	if v, err := p.path(7); err != nil || v != path {
		t.Fatal(v, err)
	}
	for _, url := range []string{"https://example.org/7/" + path, "https://3.basecampapi.com/8/" + path, "https://3.basecampapi.com/7/" + path + "?foo", "https://3.basecampapi.com/7/buckets/13/chats/555/lines.json"} {
		p.Links.Lines = url
		if _, err := p.path(7); err == nil {
			t.Fatal(url)
		}
	}
	if s := (line{Type: "Chat::Lines::RichText", Content: "<p>one &amp; two</p><div>three</div>"}).body(7, 12); s != "one & two\nthree" {
		t.Fatal(s)
	}
}
func TestCatchup(t *testing.T) {
	page1 := []int64{101, 100}
	c, m := fixture(t, func(ctx context.Context, url string, d *post, out any) error {
		if d != nil {
			t.Fatal("unexpected write")
		}
		switch url {
		case "my/profile.json":
			out.(*person).ID = 9
		case "circles.json":
			return json.Unmarshal([]byte(circles), out)
		default:
			if !strings.HasPrefix(url, path+"?") {
				t.Fatal(url)
			}
			page := page1
			if strings.HasSuffix(url, "page=2") {
				page = []int64{102, 101}
			}
			if strings.HasSuffix(url, "page=3") {
				t.Fatal("went past checkpoint")
			}
			for _, i := range page {
				author := person{ID: 8, Name: "Sam"}
				if i == 100 {
					author = person{ID: 9, Name: "Me"}
				}
				lines := out.(*[]line)
				*lines = append(*lines, line{ID: i, Content: "hi", Creator: author, Created: time.Unix(i, 0)})
			}
		}
		return nil
	})
	ctx := t.Context()
	sync := func() error { return c.syncPings(ctx, map[int64]string{}, 0) }
	m.fail = errors.New("temporary")
	if sync() == nil {
		t.Fatal("dropped failure")
	}
	m.fail = nil
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	page1 = []int64{104, 103}
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	page1 = []int64{99, 98} // Last seen line 104 was removed. Never walk into old history.
	if err := sync(); err != nil {
		t.Fatal(err)
	}
	if len(m.rooms) != 1 || fmt.Sprint(m.sends) != "[12_100 12_101 12_101 12_102 12_103 12_104]" {
		t.Fatal(len(m.rooms), m.sends)
	}
	p := samplePing()
	if *c.chat(p).Type != database.RoomTypeDM {
		t.Fatal("not DM")
	}
	p.People = append(p.People, person{ID: 10, Name: "Sue"})
	if *c.chat(p).Type != database.RoomTypeGroupDM {
		t.Fatal("not group")
	}
}
func TestReply(t *testing.T) {
	var posts []post
	user := int64(9)
	active := true
	c, matrix := fixture(t, func(ctx context.Context, url string, data *post, out any) error {
		switch url {
		case "my/profile.json":
			out.(*person).ID = user
		case "circles.json":
			if active {
				return json.Unmarshal([]byte(circles), out)
			}
		case path:
			posts = append(posts, *data)
			out.(*line).ID = 105
		default:
			t.Fatal(url)
		}
		return nil
	})
	p := &b.Portal{Portal: &database.Portal{MXID: "!ping:test.local", PortalKey: networkid.PortalKey{ID: "12", Receiver: c.identity()}}}
	m := &b.MatrixMessage{ReplyTo: &database.Message{Room: p.PortalKey, ID: "12_104"}}
	m.Event = &event.Event{ID: "$original", Sender: c.cfg.Owner}
	m.Content = &event.MessageEventContent{MsgType: event.MsgText, Body: "test"}
	m.Portal = p
	send := func(ok bool) {
		t.Helper()
		r, err := c.HandleMatrixMessage(t.Context(), m)
		if ok != (err == nil) || ok && r.DB.ID != "12_105" {
			t.Fatal(err)
		}
	}
	send(false)
	ping := samplePing()
	kv := c.login.Bridge.DB.KV
	kv.Set(t.Context(), ping.audienceKey(), ping.audience())
	// A stored audience is insufficient if Matrix failed to apply a member change.
	matrix.members = map[id.UserID]*event.MemberEventContent{
		c.cfg.Owner:     {Membership: event.MembershipJoin},
		matrix.bot.mxid: {Membership: event.MembershipJoin},
	}
	send(false)
	sam := matrix.FormatGhostMXID(c.user(8))
	matrix.members[sam] = &event.MemberEventContent{Membership: event.MembershipInvite}
	send(false)
	matrix.members[sam].Membership = event.MembershipJoin
	matrix.membershipErr = errors.New("members unavailable")
	send(false)
	matrix.membershipErr = nil
	extra := matrix.FormatGhostMXID(c.user(10))
	matrix.members[extra] = &event.MemberEventContent{Membership: event.MembershipJoin}
	send(false)
	matrix.members[extra].Membership = event.MembershipLeave
	send(true)
	send(true)
	ping.People[0].ID++
	kv.Set(t.Context(), ping.audienceKey(), ping.audience())
	send(false)
	ping.People[0].ID--
	kv.Set(t.Context(), ping.audienceKey(), ping.audience())
	m.Event.Sender = "@other:test.local"
	send(false)
	m.Event.Sender = c.cfg.Owner
	m.ReplyTo.Room.ID = "13"
	send(false)
	m.ReplyTo = nil
	user = 2
	send(false)
	user = 9
	active = false
	send(false)
	if len(posts) != 2 || posts[0].UUID == "" || posts[0] != posts[1] || posts[0].Original != 104 || posts[0].Content != "test" {
		t.Fatal(posts)
	}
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
	return m.members, m.membershipErr
}

func TestChangedGroupNeedsMatchingMembers(t *testing.T) {
	c, matrix := fixture(t, nil)
	p := samplePing()
	p.People = append(p.People, person{ID: 10, Name: "Jo"})
	matrix.members = map[id.UserID]*event.MemberEventContent{
		c.cfg.Owner:                       {Membership: event.MembershipJoin},
		matrix.bot.mxid:                   {Membership: event.MembershipJoin},
		matrix.FormatGhostMXID(c.user(8)): {Membership: event.MembershipJoin},
	}
	check := func(want bool) {
		t.Helper()
		if err := c.checkMembers(t.Context(), "!group:test.local", p); (err == nil) != want {
			t.Fatalf("expected matching group %v, got %v", want, err)
		}
	}
	check(false)
	jo := matrix.FormatGhostMXID(c.user(10))
	matrix.members[jo] = &event.MemberEventContent{Membership: event.MembershipJoin}
	check(true)
	p.People = p.People[:1]
	check(false)
	matrix.members[jo].Membership = event.MembershipLeave
	check(true)
}
