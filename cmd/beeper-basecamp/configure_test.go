package main

import (
	"os"
	"testing"

	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"
)

func TestBasecampSetup(t *testing.T) {
	t.Chdir(t.TempDir())
	const registration = `bridge:
    permissions:
        "@owner:example.org": admin
homeserver:
    websocket: true
appservice:
    id: sh-basecamp
encryption:
    allow: false
    default: false
    require: false
`
	if err := os.WriteFile("registration.yaml", []byte(registration), 0600); err != nil {
		t.Fatal(err)
	}
	if err := configure(); err != nil {
		t.Fatal(err)
	}
	if err := configure(); !os.IsExist(err) {
		t.Fatal("expected to preserve existing config", err)
	}
	c := &connector{}
	app := mxmain.BridgeMain{Connector: c, ConfigPath: "config.yaml"}
	app.LoadConfig()
	e := app.Config.Encryption
	if !e.Allow || !e.Default || !e.Require || e.PickleKey == "" || c.cfg.Owner != "@owner:example.org" {
		t.Fatal("expected encrypted owner registration")
	}
	if c.Start(t.Context()) == nil {
		t.Fatal("started without a selection")
	}
	if err := os.WriteFile("selection", []byte("7 9\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(t.Context()); err != nil || c.identity() != "7_9" {
		t.Fatal("selection failed", err)
	}
}
