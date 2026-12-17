package main

import (
	"os"
	"testing"

	"maunium.net/go/mautrix/bridgev2/matrix/mxmain"
)

const sampleRegistration = `bridge:
    permissions:
        "@owner:example.org": admin
homeserver:
    websocket: true
appservice:
    id: sh-gmail
encryption:
    allow: false
    default: false
    require: false
    appservice: true
    pickle_key: bbctl
`

func TestConfigure(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.WriteFile("registration.yaml", []byte(sampleRegistration), 0600); err != nil {
		t.Fatal(err)
	}
	if err := configure(); err != nil {
		t.Fatal(err)
	}
	if err := configure(); !os.IsExist(err) {
		t.Fatal("expected to preserve existing config", err)
	}
	fi, err := os.Stat("config.yaml")
	if err != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("config must be private", err)
	}
	c := &connector{}
	app := mxmain.BridgeMain{Connector: c, ConfigPath: "config.yaml"}
	app.LoadConfig()
	enc := app.Config.Encryption
	if !enc.Allow || !enc.Default || !enc.Require || !enc.Appservice || enc.PickleKey == "" || enc.PickleKey == "bbctl" {
		t.Error("expected required encryption with a fresh key and preserved appservice setting")
	}
	if c.cfg.Owner != "@owner:example.org" || c.cfg.AllowReplies || c.cfg.SyncReadArchive {
		t.Error("expected read-only owner")
	}
}

func TestConfigureRejectsInvalidRegistration(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, input := range []string{"", "invalid: [", "bridge: {}", sampleRegistration + "network: {}", "bridge: {permissions: {'*': admin}}"} {
		if err := os.WriteFile("registration.yaml", []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		if configure() == nil {
			t.Error("unexpected success")
		}
		if _, err := os.Stat("config.yaml"); !os.IsNotExist(err) {
			t.Fatal("unexpected config", err)
		}
	}
}
