package partnerpanels_test

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/golaravel/gofilament/pkg/filament"

	"github.com/golaravel/gofilament-affiliates/partnerpanels"
	"github.com/golaravel/gofilament-affiliates/partners"
)

// Every partner screen is on its panel's workflow map, and the map names no
// screen that is gone.
func TestPartnerMaps(t *testing.T) {
	m := newPartnerApp(t).m
	for name, tc := range map[string]struct {
		add  func(*filament.Panel, ...partnerpanels.AgentOptions)
		make func() *filament.WorkflowMap
	}{
		"agent":       {func(p *filament.Panel, o ...partnerpanels.AgentOptions) { partnerpanels.Agent(p, m, o...) }, partnerpanels.AgentMap},
		"reseller":    {func(p *filament.Panel, o ...partnerpanels.AgentOptions) { partnerpanels.Reseller(p, m, o...) }, partnerpanels.ResellerMap},
		"distributor": {func(p *filament.Panel, o ...partnerpanels.AgentOptions) { partnerpanels.Distributor(p, m, o...) }, partnerpanels.DistributorMap},
	} {
		t.Run(name, func(t *testing.T) {
			p := filament.NewPanel(name)
			tc.add(p)
			if maps := p.GetWorkflowMaps(); len(maps) != 1 || maps[0].ID() != partnerpanels.WorkflowMapID {
				t.Fatalf("maps: %v", maps)
			}
			if err := p.ValidateWorkflowMaps(); err != nil {
				t.Error(err)
			}
			var have []string
			for _, r := range p.GetResources() {
				have = append(have, r.Slug())
			}
			on := p.GetWorkflowMaps()[0].ScreenSlugs()
			slices.Sort(have)
			slices.Sort(on)
			if !slices.Equal(have, on) {
				t.Errorf("screens: %v\n    map: %v", have, on)
			}

			// the app's own map wins
			mine := tc.make().Block(filament.MapBlock("mine", "Mine"))
			own := filament.NewPanel(name).WorkflowMap(mine)
			tc.add(own)
			if maps := own.GetWorkflowMaps(); len(maps) != 1 || maps[0] != mine {
				t.Errorf("the app's map was replaced: %v", maps)
			}
			// no map when the screens are one group of another panel
			one := filament.NewPanel(name)
			tc.add(one, partnerpanels.AgentOptions{NavigationGroup: "Partners"})
			if maps := one.GetWorkflowMaps(); len(maps) > 0 {
				t.Errorf("a map in a shared panel: %v", maps)
			}
		})
	}
}

// A reseller sees the tasks of its own billing mode.
func TestResellerMapFollowsBillingMode(t *testing.T) {
	for mode, want := range map[partners.BillingMode]string{
		partners.PlatformBills: "partner-commissions partner-payout-account partner-payouts partner-statement",
		partners.PartnerPrice: "customer-prices partner-commissions partner-money partner-payout-account partner-payouts " +
			"partner-statement your-prices",
		partners.PartnerBills: "customer-invoices my-prices partner-payment partner-statements",
	} {
		t.Run(string(mode), func(t *testing.T) {
			a := newPartnerApp(t)
			ctx := context.Background()
			a.ok(t, "central", "", "POST", "partner-tiers", map[string]any{"kind": "reseller", "name": "Base", "key": "base", "rank": "1", "discount_pct": "20"})
			inv, _, _ := a.m.Invite(ctx, partners.Reseller, "r@whole.test", "Whole", "staff")
			r, err := a.m.Apply(ctx, partners.Application{Kind: partners.Reseller, Name: "Whole", Email: "r@whole.test", Invite: inv.ID})
			if err != nil {
				t.Fatal(err)
			}
			a.ok(t, "central", "", "POST", "partner-applications/"+r.ID+"/actions/approve", map[string]any{"billing_mode": string(mode)})
			r, _ = a.m.Partner(ctx, r.ID)

			req := httptest.NewRequest("GET", "http://example.com/reseller/api/maps/"+partnerpanels.WorkflowMapID, nil)
			req.Header.Set("Authorization", "Bearer t")
			req.Header.Set("X-Tenant-ID", r.TenantID)
			rec := httptest.NewRecorder()
			a.app.ServeHTTP(rec, req)
			var got struct {
				Tasks []struct{ ID, Block string }
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != 200 {
				t.Fatalf("map: %d %v %s", rec.Code, err, rec.Body)
			}
			var ids []string
			for _, x := range got.Tasks {
				if x.Block == "prices" || x.Block == "earnings" {
					ids = append(ids, x.ID)
				}
			}
			slices.Sort(ids)
			if s := strings.Join(ids, " "); s != want {
				t.Errorf("tasks: %s\n want: %s", s, want)
			}
		})
	}
}
