package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	b "maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func (c *client) user(id int64) networkid.UserID {
	return networkid.UserID(fmt.Sprintf("%d_%d", c.account, id))
}
func (c *client) IsThisUser(_ context.Context, u networkid.UserID) bool      { return u == c.user(c.me) }
func (c *client) GetUserInfo(context.Context, *b.Ghost) (*b.UserInfo, error) { return nil, nil }
func (c *client) GetChatInfo(_ context.Context, p *b.Portal) (*b.ChatInfo, error) {
	return &b.ChatInfo{Name: &p.Name}, nil
}
func (c *client) GetCapabilities(context.Context, *b.Portal) *event.RoomFeatures {
	return &event.RoomFeatures{ID: "basecamp.pings", Reply: event.CapLevelFullySupported}
}
func (p ping) key() networkid.PortalID { return networkid.PortalID(fmt.Sprint(p.ID)) }
func (p ping) message(id int64) networkid.MessageID {
	return networkid.MessageID(fmt.Sprintf("%d_%d", p.ID, id))
}

type incoming struct {
	simplevent.PreConvertedMessage
	info *b.ChatInfo
}

func (i *incoming) GetChatInfo(context.Context, *b.Portal) (*b.ChatInfo, error) { return i.info, nil }

func (c *client) chat(p ping) *b.ChatInfo {
	me := c.user(c.me)
	members := &b.ChatMemberList{IsFull: true, MemberMap: b.ChatMemberMap{
		me: {EventSender: b.EventSender{Sender: me, IsFromMe: true}, Membership: event.MembershipJoin},
	}}
	kind := database.RoomTypeGroupDM
	for _, a := range p.People {
		if a.ID <= 0 || a.ID == c.me {
			continue
		}
		u := c.user(a.ID)
		members.MemberMap[u] = b.ChatMember{EventSender: b.EventSender{Sender: u}, Membership: event.MembershipJoin, UserInfo: &b.UserInfo{Name: &a.Name}}
		if len(p.People) == 1 && p.Links.Edit == "" {
			kind = database.RoomTypeDM
			members.OtherUserID = u
		}
	}
	title := strings.Join(strings.Fields(p.Title), " ")
	if title == "" {
		title = "Private Ping"
	}
	return &b.ChatInfo{Name: &title, Type: &kind, Members: members}
}
func (c *client) deliver(ctx context.Context, p ping, l line) error {
	if l.Creator.ID <= 0 || l.Created.IsZero() {
		return errors.New("missing Ping author or timestamp")
	}
	sender := b.EventSender{Sender: c.user(l.Creator.ID), IsFromMe: l.Creator.ID == c.me}
	if !sender.IsFromMe {
		ghost, err := c.login.Bridge.GetGhostByID(ctx, sender.Sender)
		if err != nil {
			return err
		}
		ghost.UpdateInfo(ctx, &b.UserInfo{Name: &l.Creator.Name})
	}
	key := networkid.PortalKey{ID: p.key(), Receiver: c.login.ID}
	data := &b.ConvertedMessage{Parts: []*b.ConvertedMessagePart{{Type: event.EventMessage, Content: &event.MessageEventContent{MsgType: event.MsgText, Body: l.body(c.account, p.ID)}}}}
	if l.Original != nil && l.Original.ID > 0 {
		parent := p.message(l.Original.ID)
		saved, err := c.login.Bridge.DB.Message.GetFirstPartByID(ctx, c.login.ID, parent)
		if err != nil {
			return err
		}
		if saved != nil && saved.Room == key {
			data.ReplyTo = &networkid.MessageOptionalPartID{MessageID: parent}
		} else {
			quote := l.Original.Excerpt
			if quote == "" {
				quote = l.Original.Title
			}
			if quote == "" {
				quote = "Earlier message unavailable"
			}
			data.Parts[0].Content.Body = "> " + strings.Join(strings.Fields(quote), " ") + "\n\n" + data.Parts[0].Content.Body
		}
	}
	evt := &incoming{info: c.chat(p), PreConvertedMessage: simplevent.PreConvertedMessage{ID: p.message(l.ID), Data: data, EventMeta: simplevent.EventMeta{
		Type: b.RemoteEventMessage, PortalKey: key, Sender: sender, CreatePortal: true, Timestamp: l.Created,
	}}}
	for i := 0; i < 3; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		result := c.login.QueueRemoteEvent(evt)
		if !result.Success || result.Queued {
			return errors.New("Ping delivery failed")
		}
		saved, err := c.login.Bridge.DB.Message.GetFirstPartByID(ctx, c.login.ID, evt.ID)
		if err != nil {
			return err
		}
		if result.Ignored && saved == nil {
			continue
		}
		if saved == nil || saved.Room != key || saved.MXID == "" || saved.HasFakeMXID() {
			return errors.New("Ping not saved")
		}
		return nil
	}
	c.login.Log.Warn().Msg("Beeper refused a Ping line three times, skipping it")
	return nil
}

func (p ping) audienceKey() database.Key { return database.Key("basecamp.audience." + string(p.key())) }
func (p ping) audience() string {
	ids := make([]int64, 0, len(p.People))
	for _, person := range p.People {
		ids = append(ids, person.ID)
	}
	slices.Sort(ids)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprint(ids, p.Title, p.Links.Lines))))
}

// bridgev2 can acknowledge a chat update even when individual membership
// changes failed. Check actual membership before trusting a changed audience
// and again before sending, including after a restart.
func (c *client) checkMembers(ctx context.Context, room id.RoomID, p ping) error {
	if room == "" {
		return errors.New("missing Beeper room")
	}
	br := c.login.Bridge
	members, err := br.Matrix.GetMembers(ctx, room)
	if err != nil {
		return errors.New("could not check Beeper participants")
	}
	expected := make(map[id.UserID]bool)
	for _, person := range p.People {
		if person.ID <= 0 {
			return errors.New("invalid Ping participant")
		}
		if person.ID != c.me {
			expected[br.Matrix.FormatGhostMXID(c.user(person.ID))] = true
		}
	}
	mismatch := errors.New("Beeper participants do not match this Ping, check Basecamp before replying")
	if len(expected) == 0 {
		return mismatch
	}
	self := br.Matrix.FormatGhostMXID(c.user(c.me))
	for user, member := range members {
		if user == c.cfg.Owner || user == br.Bot.GetMXID() || user == self {
			continue
		}
		if member == nil || member.Membership == event.MembershipInvite {
			return mismatch
		}
		if member.Membership == event.MembershipJoin {
			if !expected[user] {
				return mismatch
			}
			delete(expected, user)
		}
	}
	if len(expected) != 0 {
		return mismatch
	}
	return nil
}

func (c *client) refreshChat(ctx context.Context, p ping) error {
	kv := c.login.Bridge.DB.KV
	last, err := kv.GetWithError(ctx, p.audienceKey())
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if last == p.audience() {
		return nil
	}
	if last != "" {
		res := c.login.QueueRemoteEvent(&simplevent.ChatInfoChange{
			EventMeta:      simplevent.EventMeta{Type: b.RemoteEventChatInfoChange, PortalKey: networkid.PortalKey{ID: p.key(), Receiver: c.login.ID}, Sender: b.EventSender{Sender: c.user(c.me), IsFromMe: true}, Timestamp: time.Now()},
			ChatInfoChange: &b.ChatInfoChange{ChatInfo: c.chat(p)},
		})
		if !res.Success || res.Queued || res.Ignored {
			return errors.New("could not refresh Ping participants")
		}
		room, err := c.login.Bridge.DB.Portal.GetByKey(ctx, networkid.PortalKey{ID: p.key(), Receiver: c.login.ID})
		if err != nil || room == nil {
			return errors.New("could not verify refreshed Ping room")
		}
		if err := c.checkMembers(ctx, room.MXID, p); err != nil {
			return err
		}
	}
	return kv.SetWithError(ctx, p.audienceKey(), p.audience())
}

// First sync loads one recent page per active Ping. Later catch-up walks
// backwards to the last complete batch, even after an interruption.
func (c *client) syncPing(ctx context.Context, p ping) error {
	path, err := p.path(c.account)
	if err != nil {
		return err
	}
	kv := c.login.Bridge.DB.KV
	key := database.Key("basecamp.latest." + string(p.key()))
	prev, err := kv.GetWithError(ctx, key)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	last, stamp, _ := strings.Cut(prev, ":")
	var boundary time.Time
	if prev != "" {
		boundary, err = time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			return errors.New("invalid Ping checkpoint")
		}
	}
	var pending []line
	found := false
	ids := map[int64]bool{}
	for page := 1; !found; page++ {
		var lines []line
		url := fmt.Sprintf("%s?sort=created_at&direction=desc&page=%d", path, page)
		if err := c.call(ctx, url, nil, &lines); err != nil {
			return err
		}
		if len(lines) == 0 {
			break
		}
		before := len(ids)
		for _, l := range lines {
			if l.ID <= 0 || l.Bucket.ID != 0 && l.Bucket.ID != p.ID || l.Bucket.Type != "" && l.Bucket.Type != "Circle" {
				return errors.New("unexpected Ping line")
			}
			if string(p.message(l.ID)) == last || l.Created.Before(boundary) {
				found = true
				break
			}
			if ids[l.ID] {
				continue
			}
			ids[l.ID] = true
			if l.Status == "" || l.Status == "active" {
				pending = append(pending, l)
			}
		}
		if prev == "" {
			break
		}
		if !found && len(ids) == before {
			return errors.New("repeated Ping page")
		}
	}
	if prev == "" && len(pending) > 15 {
		pending = pending[:15]
	}
	if err := c.refreshChat(ctx, p); err != nil {
		return err
	}
	slices.Reverse(pending)
	for _, l := range pending {
		saved, err := c.login.Bridge.DB.Message.GetFirstPartByID(ctx, c.login.ID, p.message(l.ID))
		if err != nil {
			return err
		}
		if saved == nil {
			if err = c.deliver(ctx, p, l); err != nil {
				return err
			}
		}
	}
	if len(pending) > 0 {
		latest := pending[len(pending)-1]
		return kv.SetWithError(ctx, key, string(p.message(latest.ID))+":"+latest.Created.UTC().Format(time.RFC3339Nano))
	}
	return nil
}
func (c *client) syncPings(ctx context.Context, seen map[int64]string, turn int) error {
	ps, err := c.pings(ctx)
	if err != nil {
		return err
	}
	var failure error
	for index, p := range ps {
		if p.Updated != "" && seen[p.ID] == p.Updated+p.audience() && turn%20 != index%20 {
			continue
		}
		if err := c.syncPing(ctx, p); err != nil {
			failure = err
		} else {
			seen[p.ID] = p.Updated + p.audience()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return failure
}

func (c *client) HandleMatrixMessage(ctx context.Context, m *b.MatrixMessage) (*b.MatrixMessageResponse, error) {
	if !c.IsLoggedIn() || m.OrigSender != nil || m.Event.Sender != c.cfg.Owner || m.Portal.Receiver != c.identity() || m.Event.ID == "" {
		return nil, errors.New("only the connected owner may reply")
	}
	if m.Content.MsgType != event.MsgText || strings.TrimSpace(m.Content.Body) == "" {
		return nil, errors.New("send a text reply")
	}
	data := post{Content: m.Content.Body, UUID: fmt.Sprintf("beeper-%x", sha256.Sum256([]byte(m.Event.ID)))}
	if r := m.ReplyTo; r != nil {
		prefix := string(m.Portal.ID) + "_"
		num, ok := strings.CutPrefix(string(r.ID), prefix)
		id, err := strconv.ParseInt(num, 10, 64)
		if r.Room != m.Portal.PortalKey || !ok || err != nil || id <= 0 {
			return nil, errors.New("reply must be in this Ping")
		}
		data.Original = id
	}
	ps, err := c.pings(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range ps {
		if p.key() != m.Portal.ID {
			continue
		}
		path, err := p.path(c.account)
		if err != nil {
			return nil, err
		}
		if c.login.Bridge.DB.KV.Get(ctx, p.audienceKey()) != p.audience() {
			return nil, errors.New("the Ping participants or title changed, check the updated chat before replying")
		}
		if err := c.checkMembers(ctx, m.Portal.MXID, p); err != nil {
			return nil, err
		}
		var sent line
		if err := c.call(ctx, path, &data, &sent); err != nil || sent.ID <= 0 {
			return nil, errors.New("delivery uncertain, check the Ping in Basecamp before retrying")
		}
		return &b.MatrixMessageResponse{DB: &database.Message{ID: p.message(sent.ID), SenderID: c.user(c.me), Timestamp: time.Now()}}, nil
	}
	return nil, errors.New("this Ping is no longer active")
}
