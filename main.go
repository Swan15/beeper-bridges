package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	up "go.mau.fi/util/configupgrade"
	b "maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "configure" {
		if err := configure(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "authorize" {
		send := len(os.Args) == 3 && os.Args[2] == "--send"
		modify := len(os.Args) == 3 && os.Args[2] == "--modify"
		if len(os.Args) > 2 && !send && !modify {
			fmt.Fprintln(os.Stderr, "usage: beeper-gmail authorize [--send|--modify]")
			os.Exit(2)
		}
		if err := authorize(send, modify); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	c := &connector{}
	app := mxmain.BridgeMain{Name: "beeper-gmail", DBOwner: "Swan15/beeper-bridges", URL: "https://github.com/Swan15/beeper-bridges", Version: "0.1.0", Description: "Bridge Gmail inbox threads to Beeper.", Connector: c}
	if len(os.Args) > 1 && (os.Args[1] == "reformat" || os.Args[1] == "add-images") {
		if len(os.Args) < 3 || !strings.HasPrefix(os.Args[2], "$") {
			fmt.Fprintln(os.Stderr, "usage: beeper-gmail (reformat|add-images) '$eventID' [-c config.yaml]")
			os.Exit(2)
		}
		target := id.EventID(os.Args[2])
		c.maintenance = os.Args[1]
		os.Args = append(os.Args[:1], os.Args[3:]...)
		app.PostStart = func() {
			if err := c.reformatOne(app.Bridge, target); err != nil {
				app.Log.Error().Err(err).Str("operation", c.maintenance).Msg("Could not update Beeper email")
				app.TriggerStop(1)
				return
			}
			app.Log.Info().Msg("Updated one Beeper email")
			app.TriggerStop(0)
		}
	}
	if len(os.Args) > 1 && os.Args[1] == "connect-owner" {
		if os.Getenv("BEEPER_GMAIL_LOGIN_ID") == "" {
			fmt.Fprintln(os.Stderr, "connect-owner requires BEEPER_GMAIL_LOGIN_ID")
			os.Exit(2)
		}
		b.ErrorOnUserLoginLoadFail = true
		os.Args = append(os.Args[:1], os.Args[2:]...)
		app.PostStart = func() {
			if err := c.connectOwner(app.Bridge); err != nil {
				app.Log.Error().Err(err).Msg("Could not connect configured Gmail account")
				app.TriggerStop(1)
			}
		}
	}
	app.PostInit = func() {
		// Wait for encrypted media uploads, including during a one-shot import.
		app.Config.Homeserver.AsyncMedia = false
		enc := app.Config.Encryption
		if !enc.Allow || !enc.Default || !enc.Require {
			app.Log.Fatal().Msg("Set encryption.allow, default and require to true")
		}
	}
	app.InitVersion("unknown", "unknown", "unknown")
	app.Run()
}

type settings struct {
	Owner           id.UserID `yaml:"owner"`
	ApprovedOnly    bool      `yaml:"approved_only"`
	ApprovedSenders []string  `yaml:"approved_senders"`
	SyncReadArchive bool      `yaml:"sync_read_archive"`
	AllowReplies    bool      `yaml:"allow_replies"`
	SenderName      string    `yaml:"sender_name"`
	Signature       string    `yaml:"signature"`
	SignatureHTML   string    `yaml:"signature_html"`
}
type connector struct {
	cfg         settings
	gmail       gmail
	maintenance string
}
type checkpoint struct {
	History    string `json:"history"`
	SentSynced bool   `json:"sent_synced,omitempty"`
}

func (c *connector) Init(br *b.Bridge) {
	// Acknowledge Gmail history only after synchronous portal processing.
	br.Config.PortalEventBuffer = 0
}
func (c *connector) Start(ctx context.Context) error {
	if !strings.HasPrefix(string(c.cfg.Owner), "@") || !strings.Contains(string(c.cfg.Owner), ":") {
		return errors.New("set network.owner to your full Beeper user ID")
	}
	var err error
	c.gmail, err = openGmail(context.Background(), c.cfg.AllowReplies, c.cfg.SyncReadArchive)
	return err
}
func (*connector) GetName() b.BridgeName {
	return b.BridgeName{DisplayName: "Gmail", NetworkURL: "https://mail.google.com", NetworkID: "gmail", BeeperBridgeType: "github.com/Swan15/beeper-bridges", DefaultCommandPrefix: "!gmail"}
}
func (*connector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{UserLogin: func() any { return &checkpoint{} }}
}
func (*connector) GetCapabilities() *b.NetworkGeneralCapabilities {
	return &b.NetworkGeneralCapabilities{}
}
func (c *connector) GetBridgeInfoVersion() (int, int) {
	// On either change, bridgev2 republishes capabilities in existing rooms.
	version := 1
	if c.cfg.AllowReplies {
		version++
	}
	if c.cfg.SyncReadArchive {
		version += 2
	}
	return 1, version
}
func (c *connector) GetConfig() (string, any, up.Upgrader) {
	return `owner: ''
allow_replies: false
sync_read_archive: false
sender_name: ''
signature: ''
signature_html: ''
approved_only: false
approved_senders: []`, &c.cfg, up.SimpleUpgrader(func(h up.Helper) {
			h.Copy(up.Str, "owner")
			h.Copy(up.Bool, "allow_replies")
			h.Copy(up.Bool, "sync_read_archive")
			h.Copy(up.Str, "sender_name")
			h.Copy(up.Str, "signature")
			h.Copy(up.Str, "signature_html")
			h.Copy(up.Bool, "approved_only")
			h.Copy(up.List, "approved_senders")
		})
}
func (c *connector) LoadUserLogin(_ context.Context, login *b.UserLogin) error {
	if login.UserMXID != c.cfg.Owner || !expectedAccount(login.ID) {
		return errors.New("saved login does not match the configured owner or Gmail account")
	}
	login.Client = &client{connector: c, login: login}
	return nil
}
func (*connector) GetLoginFlows() []b.LoginFlow {
	return []b.LoginFlow{{ID: "gmail", Name: "Gmail", Description: "Connect the locally authorized Gmail account"}}
}
func (c *connector) CreateLogin(_ context.Context, u *b.User, flow string) (b.LoginProcess, error) {
	if flow != "gmail" || u.MXID != c.cfg.Owner {
		return nil, errors.New("only the configured owner may connect Gmail")
	}
	return &loginProcess{c, u}, nil
}

type loginProcess struct {
	c    *connector
	user *b.User
}

func (*loginProcess) Cancel() {}
func accountID(email string) networkid.UserLoginID {
	return networkid.UserLoginID(fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(email)))))
}
func (l *loginProcess) Start(ctx context.Context) (*b.LoginStep, error) {
	saved, err := l.user.Bridge.DB.UserLogin.GetAllUserIDsWithLogins(ctx)
	if err != nil {
		return nil, err
	}
	if len(saved) > 0 || len(l.user.GetUserLogins()) != 0 {
		return nil, errors.New("one Gmail account per bridge. Use a separate configuration and bridge instance for a second account")
	}
	p, err := l.c.gmail.profile(ctx)
	if err != nil {
		return nil, err
	}
	if !expectedAccount(accountID(p.EmailAddress)) {
		return nil, errors.New("unexpected Gmail account")
	}
	login, err := l.user.NewLogin(ctx, &database.UserLogin{ID: accountID(p.EmailAddress), RemoteName: p.EmailAddress}, &b.NewLoginParams{DontReuseExisting: true})
	if err != nil {
		return nil, err
	}
	login.Client.Connect(ctx)
	return &b.LoginStep{Type: b.LoginStepTypeComplete, StepID: "gmail.connected", Instructions: "Gmail connected", CompleteParams: &b.LoginCompleteParams{UserLoginID: login.ID, UserLogin: login}}, nil
}

type client struct {
	*connector
	login     *b.UserLogin
	mu        sync.Mutex
	connected atomic.Bool
	cancel    context.CancelFunc
	done      chan struct{}
}

func (c *client) Connect(_ context.Context) {
	if c.maintenance != "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(c.login.Bridge.BackgroundCtx)
	c.cancel = cancel
	c.connected.Store(true)
	previous := c.done
	done := make(chan struct{})
	c.done = done
	go func() {
		defer close(done)
		// Serialize reconnects even if an old Matrix request is still finishing.
		if previous != nil {
			<-previous
		}
		var wg sync.WaitGroup
		if c.cfg.SyncReadArchive {
			wg.Go(func() { c.watchMailbox(ctx) })
		}
		c.poll(ctx)
		wg.Wait()
	}()
}
func (c *client) Disconnect() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		c.connected.Store(false)
		c.cancel()
		select {
		case <-c.done:
		case <-time.After(2 * time.Second):
			c.login.Log.Warn().Msg("Stopped Gmail polling while a Matrix operation finishes")
		}
		c.cancel = nil
	}
}
func (c *client) IsLoggedIn() bool             { return c.connected.Load() }
func (c *client) LogoutRemote(context.Context) { c.Disconnect() }

func (c *client) poll(ctx context.Context) {
	validated := false
	for ctx.Err() == nil {
		var err error
		if !validated {
			var p profile
			p, err = c.gmail.profile(ctx)
			if err == nil && accountID(p.EmailAddress) != c.login.ID {
				err = errors.New("different account authorized")
			}
			validated = err == nil
		}
		if validated {
			err = c.sync(ctx)
		}
		if ctx.Err() != nil {
			return
		}
		state := status.BridgeState{StateEvent: status.StateConnected}
		if err != nil {
			c.login.Log.Warn().Err(err).Msg("Gmail sync failed, retrying in 60 seconds")
			state = status.BridgeState{StateEvent: status.StateTransientDisconnect, Message: "Gmail sync failed. Check local authorization and bridge logs."}
		}
		c.login.BridgeState.Send(state)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Minute):
		}
	}
}
func (c *client) sync(ctx context.Context) error {
	checkpoint := c.login.Metadata.(*checkpoint)
	next, err := c.gmail.syncMail(ctx, c.login.RemoteName, checkpoint.History, !checkpoint.SentSynced, func(m message) error {
		var evt *incomingEmail
		var err error
		if slices.Contains(m.LabelIDs, "SENT") {
			evt, err = c.sentEvent(ctx, m)
		} else {
			evt = c.incoming(m)
		}
		if err != nil || evt == nil {
			return err
		}
		db := c.login.Bridge.DB
		// Preserve the original Beeper event on echoes, while indexing its RFC reply target.
		if evt.Sender.IsFromMe {
			saved, err := db.Message.GetFirstPartByID(ctx, c.login.ID, evt.ID)
			if err != nil {
				return err
			}
			if saved != nil {
				if saved.Room != evt.PortalKey || saved.SenderID != evt.author.ID {
					return nil
				}
				return c.rememberReference(ctx, evt, m)
			}
		} else {
			ghost, err := c.login.Bridge.GetGhostByID(ctx, evt.author.ID)
			if err != nil {
				return err
			}
			ghost.UpdateInfo(ctx, &b.UserInfo{Name: &evt.author.Name})
		}
		for _, ref := range m.replyTargets() {
			if target := db.KV.Get(ctx, evt.reference(ref)); target != "" {
				evt.Data.ReplyTo = &networkid.MessageOptionalPartID{MessageID: networkid.MessageID(target)}
				break
			}
		}
		delivered, err := c.deliver(ctx, evt)
		if err != nil || !delivered {
			return err
		}
		if images := m.images(evt.author.Name); len(images) > 0 {
			if err := c.addImages(ctx, evt, images, ""); err != nil {
				c.login.Log.Warn().Msg("Could not display all images, original available in Gmail")
			}
		}
		return c.rememberReference(ctx, evt, m)
	})
	if err == nil {
		err = ctx.Err()
	}
	if err != nil || (next == checkpoint.History && checkpoint.SentSynced) {
		return err
	}
	old := *checkpoint
	checkpoint.History = next
	checkpoint.SentSynced = true
	if err = c.login.Save(ctx); err != nil {
		*checkpoint = old
	}
	return err
}

func (c *client) rememberReference(ctx context.Context, evt *incomingEmail, m message) error {
	db := c.login.Bridge.DB
	if ref := m.header("Message-ID"); messageID.MatchString(ref) {
		key := evt.reference(ref)
		previous, err := db.KV.GetWithError(ctx, key)
		if errors.Is(err, sql.ErrNoRows) {
			return db.KV.SetWithError(ctx, key, m.ID)
		}
		if err != nil {
			return err
		}
		if previous != m.ID {
			c.login.Log.Warn().Str("gmail_id", m.ID).Msg("Duplicate Message-ID, keeping the original reply target")
		}
	}
	return nil
}

// bridgev2 reports both replays and permanent homeserver refusals as ignored.
// Only a missing record after repeated ignores is safe to skip. All other
// failures leave the history cursor in place for the next poll.
func (c *client) deliver(ctx context.Context, evt *incomingEmail) (bool, error) {
	for attempt := 1; attempt <= 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		res := c.login.QueueRemoteEvent(evt)
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if !res.Success || res.Queued {
			return false, errors.New("Beeper processing failed")
		}
		saved, err := c.login.Bridge.DB.Message.GetFirstPartByID(ctx, c.login.ID, evt.ID)
		if err != nil {
			return false, err
		}
		if saved != nil && !saved.HasFakeMXID() && saved.MXID != "" && saved.Room == evt.PortalKey {
			return true, nil
		}
		if !res.Ignored || saved != nil {
			return false, errors.New("Beeper message was not persisted")
		}
		if attempt < 3 {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(time.Duration(attempt) * 250 * time.Millisecond):
			}
		}
	}
	c.login.Log.Error().Str("gmail_id", string(evt.ID)).Msg("Beeper ignored this email three times. Skipping it, original remains in Gmail")
	return false, nil
}

func (c *client) GetCapabilities(context.Context, *b.Portal) *event.RoomFeatures {
	caps := &event.RoomFeatures{ID: "gmail.readonly"}
	if c.cfg.AllowReplies {
		caps.ID = "gmail.reply"
		caps.Reply = event.CapLevelFullySupported
	}
	if c.cfg.SyncReadArchive {
		caps.ID += ".mailbox"
		caps.Archive = true
		caps.ReadReceipts = true
	}
	return caps
}
func (c *client) HandleMatrixMessage(ctx context.Context, msg *b.MatrixMessage) (*b.MatrixMessageResponse, error) {
	if c.maintenance != "" || !c.cfg.AllowReplies {
		return nil, errors.New("Gmail is read-only")
	}
	if msg.OrigSender != nil || msg.Event.Sender != c.cfg.Owner || msg.Portal.Receiver != c.login.ID {
		return nil, errors.New("only the Gmail owner can reply")
	}
	if msg.ReplyTo == nil || msg.ReplyTo.Room != msg.Portal.PortalKey || !strings.HasPrefix(string(msg.ReplyTo.SenderID), "person_") || msg.Content.MsgType != event.MsgText || strings.TrimSpace(msg.Content.Body) == "" {
		return nil, errors.New("use Reply on a received email with a plain text response")
	}
	p, err := c.gmail.profile(ctx)
	if err != nil || accountID(p.EmailAddress) != c.login.ID {
		return nil, errors.New("check the authorized Gmail account")
	}
	sent, err := c.gmail.reply(ctx, c.cfg, p.EmailAddress, string(msg.Portal.ID), string(msg.ReplyTo.ID), msg.Content.Body)
	if err != nil {
		return nil, err
	}
	return &b.MatrixMessageResponse{DB: &database.Message{ID: networkid.MessageID(sent), SenderID: networkid.UserID(c.login.ID), Timestamp: time.Now()}}, nil
}

// When configured, pin the instance to one login even on its first start.
func expectedAccount(login networkid.UserLoginID) bool {
	expected := os.Getenv("BEEPER_GMAIL_LOGIN_ID")
	return expected == "" || expected == string(login)
}

// Local setup uses the normal owner login flow without a message to the bot.
// Require an explicit account pin so the wrong OAuth session cannot import.
func (c *connector) connectOwner(br *b.Bridge) error {
	if os.Getenv("BEEPER_GMAIL_LOGIN_ID") == "" {
		return errors.New("connect-owner requires BEEPER_GMAIL_LOGIN_ID")
	}
	ctx := br.BackgroundCtx
	u, err := br.GetUserByMXID(ctx, c.cfg.Owner)
	if err != nil {
		return err
	}
	if logins := u.GetUserLogins(); len(logins) > 0 {
		if len(logins) != 1 || !expectedAccount(logins[0].ID) {
			return errors.New("unexpected saved login")
		}
		return nil
	}
	flow, err := c.CreateLogin(ctx, u, "gmail")
	if err != nil {
		return err
	}
	_, err = flow.Start(ctx)
	return err
}
