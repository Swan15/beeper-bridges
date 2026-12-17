package main

import (
	"github.com/Swan15/beeper-bridges/internal/registration"
	"maunium.net/go/mautrix/id"
)

func configure() error {
	return registration.Configure(func(owner id.UserID) any { return settings{Owner: owner} })
}
