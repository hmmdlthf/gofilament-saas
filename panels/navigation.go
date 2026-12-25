package panels

import "github.com/golaravel/gofilament/pkg/filament"

// partnerMenu arranges a partner panel's side menu, unless the app has its
// own: a layout set before (Panel.NavigationLayout), or one group for every
// screen (AgentOptions.NavigationGroup). An app can also set its layout
// after Agent, Reseller or Distributor, such as ResellerMenu with a group of
// its own added; the last one counts. Screens no layout names keep their
// own group, below these.
func partnerMenu(p *filament.Panel, o AgentOptions, groups ...*filament.NavigationGroupDef) {
	if o.NavigationGroup != "" || len(p.NavigationLayoutSlugs()) > 0 {
		return
	}
	p.NavigationLayout(groups...)
}

// AgentMenu is the side menu of the agent panel: every screen by its slug.
func AgentMenu() []*filament.NavigationGroupDef {
	return []*filament.NavigationGroupDef{
		filament.NavGroup("Customers", "referral-codes", "referred-customers").Icon("users"),
		filament.NavGroup("Earnings", "partner-commissions", "partner-payouts", "partner-statement",
			"partner-payout-account").Icon("banknotes"),
		filament.NavGroup("My program", "partner-program", "partner-agreements", "panel-themes").Icon("identification"),
	}
}

// ResellerMenu is the side menu of the reseller panel: every screen by its slug.
func ResellerMenu() []*filament.NavigationGroupDef {
	return []*filament.NavigationGroupDef{
		filament.NavGroup("Customers", "partner-customers", "customer-invitations", "partner-transfers", "partner-access").Icon("users"),
		filament.NavGroup("Prices & invoices", "your-prices", "customer-prices", "customer-invoices", "my-prices").Icon("tag"),
		filament.NavGroup("Earnings & bills", "partner-commissions", "partner-payouts", "partner-statement",
			"partner-money", "partner-statements", "partner-payment", "partner-payout-account").Icon("banknotes"),
		filament.NavGroup("My program", "partner-program", "partner-agreements", "partner-brand",
			"panel-themes", "customer-themes").Icon("identification"),
	}
}

// DistributorMenu is the side menu of the distributor panel: every screen by its slug.
func DistributorMenu() []*filament.NavigationGroupDef {
	return []*filament.NavigationGroupDef{
		filament.NavGroup("Resellers", "my-resellers", "reseller-brands", "partner-price-lists", "reseller-statements").Icon("office-building"),
		filament.NavGroup("Earnings & bills", "partner-commissions", "partner-payouts", "partner-statements",
			"partner-payment", "partner-payout-account").Icon("banknotes"),
		filament.NavGroup("My program", "partner-program", "partner-agreements", "partner-brand",
			"panel-themes", "customer-themes").Icon("identification"),
	}
}
