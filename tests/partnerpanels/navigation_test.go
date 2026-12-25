package partnerpanels_test

import (
	"slices"
	"testing"

	"github.com/golaravel/gofilament/pkg/filament"

	"github.com/golaravel/gofilament-affiliates/partnerpanels"
)

// Every partner screen has a place in its panel's side menu, and the menu
// names no screen that is gone.
func TestPartnerMenus(t *testing.T) {
	a := newPartnerApp(t)
	m, themes := a.m, a.themes
	for name, add := range map[string]func(*filament.Panel, ...partnerpanels.AgentOptions){
		"agent":       func(p *filament.Panel, o ...partnerpanels.AgentOptions) { partnerpanels.Agent(p, m, o...) },
		"reseller":    func(p *filament.Panel, o ...partnerpanels.AgentOptions) { partnerpanels.Reseller(p, m, o...) },
		"distributor": func(p *filament.Panel, o ...partnerpanels.AgentOptions) { partnerpanels.Distributor(p, m, o...) },
	} {
		t.Run(name, func(t *testing.T) {
			p := filament.NewPanel(name)
			add(p, partnerpanels.AgentOptions{Themes: themes})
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
			add(one, partnerpanels.AgentOptions{NavigationGroup: "Partners"})
			if got := one.NavigationLayoutSlugs(); len(got) > 0 {
				t.Errorf("the app's group was ignored: %v", got)
			}
		})
	}
}
