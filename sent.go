package main

import (
	"context"
	"net/mail"
	"regexp"
	"strings"

	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
)

// Only Gmail's SENT label establishes direction. A matching From header
// alone is never evidence that a message came from the owner.
func (m message) sentReply(account string) bool {
	from, err := mail.ParseAddress(m.header("From"))
	if err != nil || !strings.EqualFold(from.Address, account) {
		return false
	}
	return m.personalHeaders() && len(m.replyTargets()) > 0
}

// Prefer a direct parent, then try recent ancestors in this thread.
func (m message) replyTargets() []string {
	var candidates []string
	if ref := strings.TrimSpace(m.header("In-Reply-To")); messageID.MatchString(ref) {
		candidates = append(candidates, ref)
	}
	refs := strings.Fields(m.header("References"))
	for i := len(refs) - 1; i >= 0 && len(candidates) < 20; i-- {
		if messageID.MatchString(refs[i]) && (len(candidates) == 0 || candidates[0] != refs[i]) {
			candidates = append(candidates, refs[i])
		}
	}
	return candidates
}

// Remove only a trailing Gmail quote. Keep inline and bottom-posted replies.
var gmailQuote = regexp.MustCompile(`(?m)^On [^\n]+(?:\n[^\n]+)? wrote:\n>(?:[^\n]*)(?:\n>[^\n]*|\n)*\z`)

func (c *client) sentEvent(ctx context.Context, m message) (*incomingEmail, error) {
	key := networkid.PortalKey{ID: networkid.PortalID(m.ThreadID), Receiver: c.login.ID}
	me := networkid.UserID(c.login.ID)
	db := c.login.Bridge.DB
	room, err := db.Portal.GetByKey(ctx, key)
	if err != nil || room == nil || room.MXID == "" {
		return nil, err
	}
	ts := m.received()
	prior, err := db.Message.GetLastNonFakePartAtOrBeforeTimeExcludingSender(ctx, key, ts, me)
	if err != nil || prior == nil || !strings.HasPrefix(string(prior.SenderID), "person_") {
		return nil, err
	}
	return c.emailEvent(m, person{ID: me, Name: "Me"}, m.sentContent(c.cfg.SenderName, c.login.RemoteName)), nil
}

func (m message) sentContent(sender, account string) *event.MessageEventContent {
	text, compact := m.preview(sender)
	if quote := gmailQuote.FindStringIndex(text); quote != nil && quote[0] > 0 {
		text = strings.TrimSpace(text[:quote[0]])
	}
	text = inlineImage.ReplaceAllString(text, "[Image]")
	if compact || len(text) > previewLimit || strings.HasSuffix(text, "[Preview only]") {
		text = limitText(text) + "\n\nOpen full reply in Gmail: " + m.gmailURL(account)
	}
	return &event.MessageEventContent{MsgType: event.MsgText, Body: text, Mentions: &event.Mentions{}}
}
