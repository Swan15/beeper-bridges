package registration

import (
	"crypto/rand"
	"errors"
	"os"
	"strings"

	"gopkg.in/yaml.v3"
	"maunium.net/go/mautrix/id"
)

// Configure prepares a new bridge from bbctl's bridgev2 registration.
// Keep the registration intact for recovery. Never print YAML errors, which
// can include a line of the registration containing credentials.
func Configure(network func(id.UserID) any) error {
	raw, err := os.ReadFile("registration.yaml")
	if err != nil {
		return err
	}
	var cfg map[string]any
	if yaml.Unmarshal(raw, &cfg) != nil {
		return errors.New("cannot parse registration.yaml")
	}
	bridge, _ := cfg["bridge"].(map[string]any)
	permissions, _ := bridge["permissions"].(map[string]any)
	var owner string
	for user, level := range permissions {
		if strings.HasPrefix(user, "@") && strings.Contains(user, ":") && level == "admin" {
			owner = user
		}
	}
	if len(permissions) != 1 || owner == "" {
		return errors.New("expected exactly one Beeper user with admin permission")
	}
	hs, _ := cfg["homeserver"].(map[string]any)
	as, _ := cfg["appservice"].(map[string]any)
	enc, _ := cfg["encryption"].(map[string]any)
	if cfg["network"] != nil || hs["websocket"] != true || as["id"] == nil || enc == nil {
		return errors.New("expected a fresh bbctl config --type bridgev2 registration")
	}
	cfg["network"] = network(id.UserID(owner))
	enc["allow"], enc["default"], enc["require"] = true, true, true
	enc["pickle_key"] = rand.Text()
	cfg["logging"] = map[string]any{
		"min_level": "warn",
		"writers":   []map[string]string{{"type": "stdout", "format": "pretty-colored"}},
	}
	out, err := yaml.Marshal(cfg)
	if err != nil {
		return errors.New("cannot encode bridge config")
	}
	f, err := os.OpenFile("config.yaml", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(out)
	return errors.Join(err, f.Close())
}
