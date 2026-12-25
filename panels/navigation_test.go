package panels_test

import (
	"slices"
	"testing"

	"github.com/golaravel/gofilament/pkg/filament"

	"github.com/golaravel/gofilament-saas/panels"
)

// Every partner screen has a place in its panel's side menu, and the menu
// names no screen that is gone.
func TestPartnerMenus(t *testing.T) {
	a := newPartnerApp(t)
	m, themes := a.m, a.themes
	for name, add := range map[string]func(*filament.Panel, ...panels.AgentOptions){
		"agent":       func(p *filament.Panel, o ...panels.AgentOptions) { panels.Agent(p, m, o...) },
		"reseller":    func(p *filament.Panel, o ...panels.AgentOptions) { panels.Reseller(p, m, o...) },
		"distributor": func(p *filament.Panel, o ...panels.AgentOptions) { panels.Distributor(p, m, o...) },
	} {
		t.Run(name, func(t *testing.T) {
			p := filament.NewPanel(name)
			add(p, panels.AgentOptions{Themes: themes})
			var have []string
			for _, r := range p.GetResources() {
				have = append(have, r.Slug())
			}
			menu := p.NavigationLayoutSlugs()
			slices.Sort(have)
			slices.Sort(menu)
			if !slices.Equal(have, menu) {
				t.Errorf("screens: %v\n   menu: %v", have, menu)
			}

			// the app's own layout, or its one group, wins
			own := filament.NewPanel(name).NavigationLayout(filament.NavGroup("Mine", "partner-program"))
			add(own)
			if got := own.NavigationLayoutSlugs(); !slices.Equal(got, []string{"partner-program"}) {
				t.Errorf("the app's layout was replaced: %v", got)
			}
			one := filament.NewPanel(name)
			add(one, panels.AgentOptions{NavigationGroup: "Partners"})
			if got := one.NavigationLayoutSlugs(); len(got) > 0 {
				t.Errorf("the app's group was ignored: %v", got)
			}
		})
	}
}
