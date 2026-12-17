package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/matrix"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

// Beeper stores Archive separately from low priority. Read the owner's private
// markers, including when their public read receipts are disabled.
type roomMarkers interface {
	GetRoomAccountData(context.Context, id.RoomID, string, any) error
	GetEvent(context.Context, id.RoomID, id.EventID) (*event.Event, error)
}

type archiveMarker struct {
	Order   int64 `json:"at_order"`
	Updated int64 `json:"updated_ts"`
}
type position struct {
	Event   id.EventID
	Order   int64
	Updated int64
}

func (c *client) watchMailbox(ctx context.Context) {
	if !c.cfg.SyncReadArchive || c.maintenance != "" || c.login.UserMXID != c.cfg.Owner {
		return
	}
	// Snapshot existing rooms once. An already populated marker in an old
	// room is a baseline. A newly created room starts with no messages read.
	var initial map[id.RoomID]bool
	for ctx.Err() == nil {
		rooms, err := c.login.Bridge.DB.Portal.GetAllWithMXID(ctx)
		if err != nil {
			c.login.Log.Warn().Msg("Could not list Gmail rooms for mailbox sync")
		} else {
			if initial == nil {
				initial = make(map[id.RoomID]bool)
				for _, room := range rooms {
					initial[room.MXID] = true
				}
			}
			for _, room := range rooms {
				if ctx.Err() != nil {
					return
				}
				if room.Receiver != c.login.ID || room.MXID == "" {
					continue
				}
				puppet, ok := c.login.User.DoublePuppet(ctx).(*matrix.ASIntent)
				if !ok || puppet.GetMXID() != c.cfg.Owner {
					c.login.Log.Warn().Msg("Mailbox sync needs Beeper owner access")
					break
				}
				mx := puppet.Matrix().Client
				round, cancel := context.WithTimeout(ctx, 45*time.Second)
				err = c.syncRoom(round, mx, room, initial[room.MXID])
				cancel()
				if err != nil && ctx.Err() == nil {
					c.login.Log.Warn().Msg("Read/archive sync failed for one Gmail conversation, will retry")
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(200 * time.Millisecond):
				}
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(25 * time.Second):
		}
	}
}

func marker(ctx context.Context, mx roomMarkers, room id.RoomID, name string, out any) error {
	err := mx.GetRoomAccountData(ctx, room, name, out)
	if errors.Is(err, mautrix.MNotFound) {
		return nil
	}
	return err
}

func (c *client) roomOrder(ctx context.Context, mx roomMarkers, room id.RoomID, eventID id.EventID) (int64, error) {
	// Room event order is immutable. Persist each lookup so long threads
	// continue where the previous pass timed out.
	kv := c.login.Bridge.DB.KV
	key := database.Key(fmt.Sprintf("gmail.order.%s.%s.%s", c.login.ID, room, eventID))
	cached, err := kv.GetWithError(ctx, key)
	if err == nil {
		return strconv.ParseInt(cached, 10, 64)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, err
	}
	evt, err := mx.GetEvent(ctx, room, eventID)
	if err != nil {
		return 0, err
	}
	if evt == nil || evt.ID != eventID || evt.RoomID != room || evt.Unsigned.BeeperHSOrder <= 0 {
		return 0, errors.New("invalid Beeper room order")
	}
	order := evt.Unsigned.BeeperHSOrder
	return order, kv.SetWithError(ctx, key, strconv.FormatInt(order, 10))
}

func (c *client) syncRoom(ctx context.Context, mx roomMarkers, room *database.Portal, existing bool) error {
	if !c.cfg.SyncReadArchive || c.maintenance != "" || c.login.UserMXID != c.cfg.Owner || room.Receiver != c.login.ID || room.MXID == "" {
		return nil
	}
	// A missing read event or a failed Gmail write must not swallow the
	// other action. Keep a separate cursor for each label.
	read := c.syncPosition(ctx, mx, room, existing, "UNREAD")
	archive := c.syncPosition(ctx, mx, room, existing, "INBOX")
	return errors.Join(read, archive)
}

func (c *client) currentPosition(ctx context.Context, mx roomMarkers, room id.RoomID, label string, old position) (position, error) {
	if label == "INBOX" {
		var done archiveMarker
		err := marker(ctx, mx, room, "com.beeper.inbox.done", &done)
		return position{Order: done.Order, Updated: done.Updated}, err
	}
	var read event.FullyReadEventContent
	if err := marker(ctx, mx, room, "m.fully_read", &read); err != nil {
		return old, err
	}
	if read.EventID == "" || read.EventID == old.Event {
		return old, nil
	}
	order, err := c.roomOrder(ctx, mx, room, read.EventID)
	return position{Event: read.EventID, Order: max(old.Order, order)}, err
}

func (c *client) syncPosition(ctx context.Context, mx roomMarkers, room *database.Portal, existing bool, label string) error {
	kv := c.login.Bridge.DB.KV
	key := database.Key(fmt.Sprintf("gmail.mailbox.%s.%s.%s", c.login.ID, room.MXID, label))
	raw, err := kv.GetWithError(ctx, key)
	first := errors.Is(err, sql.ErrNoRows)
	var old position
	if !first {
		if err != nil {
			return err
		}
		if err = json.Unmarshal([]byte(raw), &old); err != nil {
			return err
		}
	}
	next, err := c.currentPosition(ctx, mx, room.MXID, label, old)
	if err != nil || (!first && old == next) {
		return err
	}
	lower := old.Order
	if label == "INBOX" {
		lower = 0
	}
	if (!first || !existing) && next.Order > lower {
		if err = c.applyPosition(ctx, mx, room, label, lower, next.Order); err != nil {
			return err
		}
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return err
	}
	return kv.SetWithError(ctx, key, string(encoded))
}

// Use server order, not email dates. This also handles images, edits and
// old replies delivered after a newer email. Never include unbridged mail.
func (c *client) applyPosition(ctx context.Context, mx roomMarkers, room *database.Portal, label string, lower, upper int64) error {
	rows, err := c.login.Bridge.DB.Message.IterPortalMessages(ctx, room.PortalKey).AsList()
	if err != nil {
		return err
	}
	var ids []string
	for _, row := range rows {
		if row.PartID != "" || row.MXID == "" || row.HasFakeMXID() || !strings.HasPrefix(string(row.SenderID), "person_") {
			continue
		}
		order, err := c.roomOrder(ctx, mx, room.MXID, row.MXID)
		if err != nil {
			return err
		}
		if order > lower && order <= upper {
			ids = append(ids, string(row.ID))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	profile, err := c.gmail.profile(ctx)
	if err != nil || accountID(profile.EmailAddress) != c.login.ID {
		return errors.New("Gmail account mismatch")
	}
	if err = c.gmail.removeLabel(ctx, ids, label); err != nil {
		return err
	}
	c.login.Log.Info().Str("removed_label", label).Int("messages", len(ids)).Msg("Applied Beeper action to Gmail")
	return nil
}

func (g gmail) removeLabel(ctx context.Context, ids []string, label string) error {
	if label != "UNREAD" && label != "INBOX" {
		return errors.New("unsupported Gmail label")
	}
	for batch := range slices.Chunk(ids, 1000) {
		body := map[string][]string{"ids": batch, "removeLabelIds": {label}}
		if err := g.request(ctx, "messages/batchModify", nil, body, nil); err != nil {
			return err
		}
	}
	return nil
}
