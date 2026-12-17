package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strings"

	b "maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"
)

type person struct {
	ID   networkid.UserID
	Name string
}

var automatedLocal = regexp.MustCompile(`(?i)(^|[._+-])(no[._-]?reply|do[._-]?not[._-]?reply|donotreply|notifications?|notify|alerts?|mailer[._-]?daemon|postmaster|bounce[s]?|news(letter)?s?|automated|receipts?|billing|marketing|updates?|digest|robot|bot|calendar|invites?|reminders?)([._+-]|$)`)
var automaticSubject = regexp.MustCompile(`(?i)^(automatic reply|auto[ -]?reply|out of (the )?office|delivery status notification|undeliverable|mail delivery failed|invitation:|accepted:|declined:|tentative:|updated invitation:|security alert|your (verification|login|security|one.time) code|password reset|verify your (email|account))`)

func (m message) personalHeaders() bool {
	fromCount := 0
	for _, h := range m.Payload.Headers {
		switch strings.ToLower(h.Name) {
		case "from":
			fromCount++
		case "list-id", "list-unsubscribe", "list-post", "x-auto-response-suppress", "x-autoreply", "x-autorespond", "feedback-id", "x-campaign-id", "x-mailgun-campaign", "x-cron-env":
			return false
		case "auto-submitted":
			if !strings.EqualFold(strings.TrimSpace(h.Value), "no") {
				return false
			}
		case "precedence":
			if slices.Contains([]string{"bulk", "list", "junk", "auto_reply"}, strings.ToLower(strings.TrimSpace(h.Value))) {
				return false
			}
		case "return-path":
			if strings.TrimSpace(h.Value) == "<>" {
				return false
			}
		}
	}

	return fromCount == 1 && !automaticSubject.MatchString(strings.TrimSpace(m.header("Subject")))
}

// Gmail categories are hints. Exclude known machine traffic first, even when
// the address belongs to a person who also sends ordinary email.
func (cfg settings) person(m message, account string) (person, bool) {
	for _, label := range m.LabelIDs {
		switch label {
		case "CATEGORY_PROMOTIONS", "CATEGORY_UPDATES", "CATEGORY_SOCIAL", "CATEGORY_FORUMS", "SPAM", "TRASH", "SENT", "DRAFT":
			return person{}, false
		}
	}
	addr, err := mail.ParseAddress(m.header("From"))
	if err != nil || !m.personalHeaders() || strings.EqualFold(addr.Address, account) {
		return person{}, false
	}
	local, _, _ := strings.Cut(addr.Address, "@")
	if automatedLocal.MatchString(local) {
		return person{}, false
	}
	if cfg.ApprovedOnly && !slices.ContainsFunc(cfg.ApprovedSenders, func(s string) bool { return strings.EqualFold(strings.TrimSpace(s), addr.Address) }) {
		return person{}, false
	}
	name := singleLine(addr.Name)
	if name == "" {
		name = addr.Address
	}
	return person{ID: networkid.UserID("person_" + accountID(addr.Address)), Name: name}, true
}

func (c *client) IsThisUser(_ context.Context, u networkid.UserID) bool {
	return u == networkid.UserID(c.login.ID)
}
func (c *client) GetUserInfo(_ context.Context, ghost *b.Ghost) (*b.UserInfo, error) {
	// The incoming email supplies the display name before delivery.
	if ghost.ID == networkid.UserID(c.login.ID) {
		name := "Me"
		return &b.UserInfo{Name: &name}, nil
	}
	return nil, nil
}
func (c *client) GetChatInfo(_ context.Context, p *b.Portal) (*b.ChatInfo, error) {
	return &b.ChatInfo{Name: &p.Name}, nil
}

type incomingEmail struct {
	simplevent.PreConvertedMessage
	subject string
	author  person
	source  *b.UserLogin
}

func (e *incomingEmail) GetChatInfo(_ context.Context, portal *b.Portal) (*b.ChatInfo, error) {
	subject := singleLine(e.subject)
	if subject == "" {
		subject = "(no subject)"
	}
	name := e.author.Name + " · " + subject
	if len([]rune(name)) > 140 {
		name = string([]rune(name)[:140]) + "…"
	}
	me := networkid.UserID(e.PortalKey.Receiver)
	kind := database.RoomTypeDM
	other := e.author.ID
	if portal != nil && (portal.RoomType == database.RoomTypeGroupDM || (portal.OtherUserID != "" && portal.OtherUserID != other)) {
		kind = database.RoomTypeGroupDM
		other = ""
		name = subject
	}
	return &b.ChatInfo{Name: &name, Type: &kind, Members: &b.ChatMemberList{OtherUserID: other, MemberMap: b.ChatMemberMap{
		e.author.ID: {EventSender: b.EventSender{Sender: e.author.ID}, Membership: event.MembershipJoin, UserInfo: &b.UserInfo{Name: &e.author.Name}},
		me:          {EventSender: b.EventSender{Sender: me, IsFromMe: true}, Membership: event.MembershipJoin},
	}}}, nil
}

func (c *client) incoming(m message) *incomingEmail {
	author, ok := c.cfg.person(m, c.login.RemoteName)
	if !ok {
		return nil
	}
	return c.emailEvent(m, author, m.chatContent(c.login.RemoteName, author.Name))
}

func (c *client) emailEvent(m message, author person, content *event.MessageEventContent) *incomingEmail {
	sent := author.ID == networkid.UserID(c.login.ID)
	incoming := &incomingEmail{source: c.login, author: author, subject: m.header("Subject"), PreConvertedMessage: simplevent.PreConvertedMessage{
		ID: networkid.MessageID(m.ID),
		EventMeta: simplevent.EventMeta{
			Type:         b.RemoteEventMessage,
			PortalKey:    networkid.PortalKey{ID: networkid.PortalID(m.ThreadID), Receiver: c.login.ID},
			Sender:       b.EventSender{Sender: author.ID, IsFromMe: sent},
			CreatePortal: !sent, Timestamp: m.received(),
		},
		Data: &b.ConvertedMessage{Parts: []*b.ConvertedMessagePart{{Type: event.EventMessage, Content: content}}},
	}}
	if !sent {
		incoming.PreHandleWithResultFunc = incoming.addParticipant
	}
	return incoming
}

// Bind RFC message IDs to this mailbox and thread. A forged In-Reply-To
// cannot quote mail in a different room.
func (e *incomingEmail) reference(id string) database.Key {
	return database.Key(fmt.Sprintf("gmail.%x", sha256.Sum256([]byte(string(e.PortalKey.Receiver)+"\x00"+string(e.PortalKey.ID)+"\x00"+id))))
}

// When a second person joins an email thread, preserve the original DM's
// history and identify future authors in the same group conversation.
func (e *incomingEmail) addParticipant(ctx context.Context, portal *b.Portal) *b.EventHandlingResult {
	if portal.OtherUserID != e.author.ID {
		info, _ := e.GetChatInfo(ctx, portal)
		if portal.RoomType == database.RoomTypeGroupDM {
			info.Name = nil
		}
		portal.UpdateInfo(ctx, info, e.source, nil, e.Timestamp)
	}
	return nil
}
