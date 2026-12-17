package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Swan15/beeper-bridges/internal/registration"

	up "go.mau.fi/util/configupgrade"
	b "maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/id"
)

type connector struct {
	cfg struct {
		Owner id.UserID `yaml:"owner"`
	}
	account, me int64
	call        request
}

func configure() error {
	return registration.Configure(func(owner id.UserID) any {
		return map[string]id.UserID{"owner": owner}
	})
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "configure" {
		if err := configure(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	c := &connector{}
	app := mxmain.BridgeMain{Name: "beeper-basecamp", DBOwner: "Swan15/beeper-basecamp", URL: "https://github.com/Swan15/beeper-bridges/tree/main/cmd/beeper-basecamp", Version: "0.1.0", Description: "Basecamp private Pings for Beeper", Connector: c}
	b.ErrorOnUserLoginLoadFail = true
	app.PostInit = func() {
		e := app.Config.Encryption
		if !e.Allow || !e.Default || !e.Require {
			app.Log.Fatal().Msg("Beeper encryption is required")
		}
	}
	app.PostStart = func() {
		if _, err := os.Stat("connect-owner"); err == nil {
			if err = c.connectOwner(app.Bridge); err != nil {
				app.Log.Error().Err(err).Msg("Could not connect Basecamp")
				app.TriggerStop(1)
			} else if err = os.Remove("connect-owner"); err != nil {
				app.TriggerStop(1)
			}
		}
	}
	app.InitVersion("unknown", "unknown", "unknown")
	app.Run()
}
func (c *connector) Init(br *b.Bridge) { br.Config.PortalEventBuffer = 0 }
func (c *connector) Start(context.Context) error {
	if !strings.HasPrefix(string(c.cfg.Owner), "@") || !strings.Contains(string(c.cfg.Owner), ":") {
		return errors.New("set network.owner")
	}
	data, err := os.ReadFile("selection")
	if err != nil {
		return errors.New("complete Basecamp sign-in first")
	}
	if _, err = fmt.Sscan(string(data), &c.account, &c.me); err != nil || c.account <= 0 || c.me <= 0 {
		return errors.New("invalid Basecamp selection")
	}
	c.call = cli(c.account)
	return nil
}
func (*connector) GetName() b.BridgeName {
	return b.BridgeName{DisplayName: "Basecamp", NetworkURL: "https://3.basecamp.com", NetworkID: "basecamp", BeeperBridgeType: "github.com/Swan15/beeper-bridges/cmd/beeper-basecamp", DefaultCommandPrefix: "!basecamp"}
}
func (*connector) GetDBMetaTypes() database.MetaTypes { return database.MetaTypes{} }
func (*connector) GetCapabilities() *b.NetworkGeneralCapabilities {
	return &b.NetworkGeneralCapabilities{}
}
func (*connector) GetBridgeInfoVersion() (int, int) { return 1, 1 }
func (c *connector) GetConfig() (string, any, up.Upgrader) {
	return "owner: ''", &c.cfg, up.SimpleUpgrader(func(h up.Helper) { h.Copy(up.Str, "owner") })
}
func (c *connector) identity() networkid.UserLoginID {
	return networkid.UserLoginID(fmt.Sprintf("%d_%d", c.account, c.me))
}
func (c *connector) LoadUserLogin(_ context.Context, l *b.UserLogin) error {
	if l.UserMXID != c.cfg.Owner || l.ID != c.identity() {
		return errors.New("wrong Basecamp or Beeper account")
	}
	l.Client = &client{connector: c, login: l}
	return nil
}

// Sign-in happens on the bridge host. No password or consent code is sent over chat.
func (*connector) GetLoginFlows() []b.LoginFlow { return nil }
func (*connector) CreateLogin(context.Context, *b.User, string) (b.LoginProcess, error) {
	return nil, errors.New("use the sign-in script on the bridge host")
}
func (c *connector) connectOwner(br *b.Bridge) error {
	ctx := br.BackgroundCtx
	user, err := br.GetUserByMXID(ctx, c.cfg.Owner)
	if err != nil {
		return err
	}
	if ls := user.GetUserLogins(); len(ls) > 0 {
		if len(ls) == 1 && ls[0].ID == c.identity() {
			return nil
		}
		return errors.New("other login present")
	}
	if _, err = c.pings(ctx); err != nil {
		return err
	}
	l, err := user.NewLogin(ctx, &database.UserLogin{ID: c.identity(), RemoteName: "Basecamp Pings"}, &b.NewLoginParams{DontReuseExisting: true})
	if err != nil {
		return err
	}
	l.Client.Connect(ctx)
	return nil
}

type client struct {
	*connector
	login  *b.UserLogin
	mu     sync.Mutex
	cancel context.CancelFunc
	done   chan struct{}
	online atomic.Bool
}

func (c *client) Connect(context.Context) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(c.login.Bridge.BackgroundCtx)
	c.cancel = cancel
	previous := c.done
	done := make(chan struct{})
	c.done = done
	c.online.Store(true)
	go func() {
		defer close(done)
		if previous != nil {
			<-previous
		}
		seen := map[int64]string{}
		for turn := 0; ctx.Err() == nil; turn++ {
			err := c.syncPings(ctx, seen, turn)
			if ctx.Err() != nil {
				return
			}
			state := status.BridgeState{StateEvent: status.StateConnected}
			if err != nil {
				c.login.Log.Warn().Err(err).Msg("Basecamp sync incomplete")
				state = status.BridgeState{StateEvent: status.StateTransientDisconnect, Message: "Check Basecamp sign-in and Ping access on the bridge host"}
			}
			c.login.BridgeState.Send(state)
			select {
			case <-ctx.Done():
				return
			case <-time.After(45 * time.Second):
			}
		}
	}()
}
func (c *client) Disconnect() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.online.Store(false)
	if c.cancel != nil {
		c.cancel()
		c.cancel = nil
	}
}
func (c *client) IsLoggedIn() bool             { return c.online.Load() }
func (c *client) LogoutRemote(context.Context) { c.Disconnect() }
