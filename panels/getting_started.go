package panels

import (
	"fmt"
	"strings"

	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/widgets"

	"github.com/golaravel/gofilament-saas/partners"
)

// stepScreens are the partner panel screens each onboarding step is done
// on, by step key ("first_customer" depends on the kind).
var stepScreens = map[string]string{
	partners.StepAgreement:     "partner-agreements",
	partners.StepProfile:       "partner-program",
	partners.StepPayoutAccount: "partner-payout-account",
	partners.StepBilling:       "partner-payment",
	partners.StepPrices:        "your-prices",
}

var firstCustomerScreens = map[partners.Kind]string{
	partners.Agent:       "referral-codes",
	partners.Reseller:    "partner-customers",
	partners.Distributor: "my-resellers",
}

// gettingStarted is the partner panel's Getting started page while the
// partner is onboarding: each step with its state and a link to the
// screen it is done on, and a bar of the required steps done.
func gettingStarted(m *partners.Manager, o AgentOptions) (*widgets.QuickActionsWidget, *widgets.ProgressWidget) {
	onboarding := func(ctx *filament.Context) bool {
		p, err := o.PartnerOf(ctx)
		return err == nil && p.Status == partners.Onboarding
	}
	steps := func(ctx *filament.Context) (*partners.Partner, []partners.StepState) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, nil
		}
		list, err := m.Checklist(ctx.GoContext(), p.ID)
		if err != nil {
			return nil, nil
		}
		return p, list
	}
	list := widgets.NewQuickActionsWidget("Getting started").
		Description("Finish these steps to start earning. Each one opens the screen it is done on.").
		Actions(func(ctx *filament.Context) []widgets.QuickActionItem {
			p, list := steps(ctx)
			if p == nil {
				return nil
			}
			training := ""
			if set, err := m.Settings(ctx.GoContext()); err == nil {
				training = set.TrainingURL
			}
			base := strings.TrimRight(ctx.Panel().GetPath(), "/") + "/#/resources/"
			var out []widgets.QuickActionItem
			for i, s := range list {
				it := widgets.QuickActionItem{Label: fmt.Sprintf("%d. %s", i+1, s.Label), Icon: "heroicon-arrow-right-circle",
					Color: "amber", Badge: "To do", Description: s.Hint}
				if !s.Required {
					it.Badge = "Optional"
					it.Color = "sky"
				}
				if s.Done {
					it.Badge, it.Color, it.Icon, it.Description = "Done", "emerald", "heroicon-check-circle", ""
				}
				switch {
				case s.Key == partners.StepTraining:
					it.URL = training
				case s.Key == partners.StepFirstCustomer:
					it.URL = base + firstCustomerScreens[p.Kind]
				case stepScreens[s.Key] != "":
					it.URL = base + stepScreens[s.Key]
				}
				out = append(out, it)
			}
			return out
		})
	list.Span(3).Key("partner-getting-started").VisibleWhen(onboarding)
	bar := widgets.NewProgressWidget("Your progress").Items(func(ctx *filament.Context) []widgets.ProgressItem {
		_, list := steps(ctx)
		done, total := 0, 0
		for _, s := range list {
			if !s.Required {
				continue
			}
			total++
			if s.Done {
				done++
			}
		}
		if total == 0 {
			return nil
		}
		return []widgets.ProgressItem{{Label: "Required steps", Current: float64(done), Max: float64(total),
			Percentage: float64(done) * 100 / float64(total), Color: "emerald",
			Subtitle: fmt.Sprintf("%d of %d done: you become active when all are done", done, total)}}
	})
	bar.Span(3).Key("partner-getting-started-progress").VisibleWhen(onboarding)
	return list, bar
}
