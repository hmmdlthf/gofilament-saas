package main

import (
	"errors"
	"strings"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/golaravel/pkg/auth"
)

// demoPassword is shown on the login screens: these are public accounts.
const demoPassword = "demo"

// Seat is one demo login: a person on one panel, in one tenant.
type Seat struct {
	Key, Name, Email, Panel, Tenant string
}

// Seats are the six demo logins. Their tenants are fixed so a token issued
// before a reset still works on the new data. Partner seats' tenants are
// fixed strings; ProvisionTenant gives them to the partner whose email is
// the seat's (partners picks its own IDs).
var Seats = []Seat{
	{"platform", "Priya Platform", "admin@cloudly.test", "platform", ""},
	{"owner", "Omar Owner", "owner@northwind.test", "app", "northwind"},
	{"client", "Chloe Client", "owner@bluebird.test", "app", "bluebird"},
	{"agent", "Ari Agent", "ari@agents.test", "agent", "org-p-ari"},
	{"reseller", "Rae Reseller", "rae@stackshop.test", "reseller", "org-p-rae"},
	{"distributor", "Dan Distributor", "dan@widewave.test", "distributor", "org-p-dan"},
}

// SeatByToken finds the seat a token ("demo-<key>") belongs to.
func SeatByToken(token string) (Seat, bool) {
	key, ok := strings.CutPrefix(token, "demo-")
	if !ok {
		return Seat{}, false
	}
	for _, s := range Seats {
		if s.Key == key {
			return s, true
		}
	}
	return Seat{}, false
}

func (s Seat) panelUser() *filament.PanelUser {
	return &filament.PanelUser{ID: s.Key, Login: s.Email, Name: s.Name, Email: s.Email, Role: s.Key}
}

// seatAuth signs a seat in on its own panel only.
func seatAuth(panel string) filament.AuthValidatorFunc {
	return func(_ *filament.Context, username, password string) (auth.Authenticatable, string, error) {
		for _, s := range Seats {
			if s.Panel == panel && strings.EqualFold(s.Email, strings.TrimSpace(username)) && password == demoPassword {
				return s.panelUser(), "demo-" + s.Key, nil
			}
		}
		return nil, "", errors.New("use one of the demo accounts")
	}
}

// seatToken accepts a seat's token on its own panel only.
func seatToken(panel string) filament.TokenValidatorFunc {
	return func(_ *filament.Context, token string) (auth.Authenticatable, error) {
		if s, ok := SeatByToken(token); ok && s.Panel == panel {
			return s.panelUser(), nil
		}
		return nil, errors.New("invalid token")
	}
}

// seatTenants lets a seat use its own tenant and no other.
func seatTenants() *filament.TenantConfig {
	return &filament.TenantConfig{CanAccessTenant: func(ctx *filament.Context, key string) bool {
		u := ctx.User()
		if u == nil {
			return false
		}
		for _, s := range Seats {
			if s.Email == u.GetAuthIdentifier() {
				return s.Tenant != "" && s.Tenant == key
			}
		}
		return false
	}}
}
