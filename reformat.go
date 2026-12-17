package main

import (
	"context"
	"errors"
	"strings"
	"time"

	b "maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func (c *connector) reformatOne(br *b.Bridge, target id.EventID) error {
	ctx := br.BackgroundCtx
	owner, err := br.GetExistingUserByMXID(ctx, c.cfg.Owner)
	if err != nil || owner == nil {
		return errors.New("bridge owner unavailable")
	}
	logins := owner.GetUserLogins()
	if len(logins) != 1 {
		return errors.New("expected one Gmail login")
	}
	gmailClient, ok := logins[0].Client.(*client)
	if !ok {
		return errors.New("Gmail client unavailable")
	}
	return gmailClient.reformat(ctx, target)
}

// Reformat exactly one existing incoming event. Never create a replacement
// room or fall back to sending a new message when the target doesn't match.
func (c *client) reformat(ctx context.Context, target id.EventID) error {
	db := c.login.Bridge.DB.Message
	row, err := db.GetPartByMXID(ctx, target)
	if err != nil {
		return err
	}
	if row == nil || row.HasFakeMXID() || row.PartID != "" || row.Room.Receiver != c.login.ID || (row.EditCount != 0 && c.maintenance != "add-images") ||
		!strings.HasPrefix(string(row.SenderID), "person_") || row.ReplyTo.MessageID != "" || row.ThreadRoot != "" {
		return errors.New("expected an unedited, standalone received email")
	}
	profile, err := c.gmail.profile(ctx)
	if err != nil || accountID(profile.EmailAddress) != c.login.ID || c.login.UserMXID != c.cfg.Owner {
		return errors.New("Gmail account or owner mismatch")
	}
	m, err := c.gmail.get(ctx, string(row.ID))
	if err != nil {
		return err
	}
	incoming := c.incoming(m)
	if incoming == nil || incoming.PortalKey != row.Room || incoming.Sender.Sender != row.SenderID {
		return errors.New("Gmail sender or thread mismatch")
	}
	if c.maintenance == "add-images" {
		return c.addImages(ctx, incoming, m.images(incoming.author.Name), target)
	}
	edit := &simplevent.Message[*event.MessageEventContent]{
		EventMeta:     simplevent.EventMeta{Type: b.RemoteEventEdit, PortalKey: row.Room, Sender: incoming.Sender, Timestamp: time.Now()},
		TargetMessage: row.ID,
		Data:          incoming.Data.Parts[0].Content,
		ConvertEditFunc: func(_ context.Context, portal *b.Portal, _ b.MatrixAPI, existing []*database.Message, content *event.MessageEventContent) (*b.ConvertedEdit, error) {
			for _, text := range existing {
				if text.PartID == "" && text.MXID == target && text.EditCount == 0 && text.Room == row.Room && portal.PortalKey == row.Room {
					text.EditCount++
					return &b.ConvertedEdit{ModifiedParts: []*b.ConvertedEditPart{{Part: text, Type: event.EventMessage, Content: content}}}, nil
				}
			}
			return nil, b.ErrIgnoringRemoteEvent
		},
	}
	result := c.login.QueueRemoteEvent(edit)
	if !result.Success || result.Ignored || result.Queued {
		return errors.New("Beeper edit not confirmed")
	}
	return nil
}
