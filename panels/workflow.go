package panels

import "github.com/golaravel/gofilament/pkg/filament"

// WorkflowMapID is the id of the partner panels' workflow map
// (#/maps/workflow).
const WorkflowMapID = "workflow"

// partnerWorkflow gives a partner panel its Workflow screen: the partner's
// day-to-day work as blocks of tasks joined by arrows. It is left out when
// the app declared a map with the same id before (such as ResellerMap with a
// block of its own added), and when the partner screens are one group in a
// panel with other work (AgentOptions.NavigationGroup).
func partnerWorkflow(p *filament.Panel, o AgentOptions, m *filament.WorkflowMap) {
	if o.NavigationGroup != "" {
		return
	}
	for _, own := range p.GetWorkflowMaps() {
		if own.ID() == m.ID() {
			return
		}
	}
	p.WorkflowMap(m)
}

func newPartnerMap() *filament.WorkflowMap {
	return filament.NewWorkflowMap(WorkflowMapID).Label("Workflow").Icon("map").NavigationSort(-1)
}

// addProgram is the block every partner has: who they are to the platform.
func addProgram(m *filament.WorkflowMap, block *filament.WorkflowMapBlock, brand bool) {
	m.Block(block.Icon("identification"))
	m.Task(filament.MapScreen("partner-program", "program").Label("My program").LeadsTo("partner-agreements"))
	agreements := filament.MapScreen("partner-agreements", "program").Label("Agreements")
	m.Task(agreements)
	if brand {
		agreements.LeadsTo("partner-brand")
		m.Task(filament.MapScreen("partner-brand", "program").Label("My brand"))
	}
}

// AgentMap is the workflow map of the agent panel: every screen by its slug.
func AgentMap() *filament.WorkflowMap {
	m := newPartnerMap().
		Block(filament.MapBlock("customers", "Customers").At(0, 0).Span(2, 1).Icon("users")).
		Block(filament.MapBlock("earnings", "Earnings").At(0, 1).Span(3, 1).Icon("banknotes")).
		Task(filament.MapScreen("referral-codes", "customers").Label("Referral links").LeadsTo("referred-customers")).
		Task(filament.MapScreen("referred-customers", "customers").Label("My customers").LeadsTo("partner-commissions")).
		Task(filament.MapScreen("partner-commissions", "earnings").Label("Commissions").LeadsTo("partner-payouts")).
		Task(filament.MapScreen("partner-payouts", "earnings").Label("Payouts").LeadsTo("partner-statement")).
		Task(filament.MapScreen("partner-statement", "earnings").Label("Statement")).
		Task(filament.MapScreen("partner-payout-account", "earnings").Label("Where I'm paid").Feeds("partner-payouts"))
	addProgram(m, filament.MapBlock("program", "My program").At(2, 0), false)
	return m
}

// ResellerMap is the workflow map of the reseller panel: every screen by its
// slug. A reseller sees the prices, invoices and earnings of its own billing
// mode, so those tasks have no fixed cells.
func ResellerMap() *filament.WorkflowMap {
	m := newPartnerMap().
		Block(filament.MapBlock("customers", "Customers").At(0, 0).Span(3, 1).Icon("users")).
		Block(filament.MapBlock("prices", "Prices & invoices").At(0, 1).Span(3, 1).Icon("tag")).
		Block(filament.MapBlock("earnings", "Earnings & bills").At(0, 2).Span(3, 1).Icon("banknotes")).
		Task(filament.MapScreen("customer-invitations", "customers").Label("Invite a customer").Opens(filament.MapCreate).Cell(0, 0).
			LeadsTo("partner-customers")).
		Task(filament.MapScreen("partner-customers", "customers").Label("My customers").Cell(1, 0).
			LeadsTo("partner-access", "customer-prices", "customer-invoices", "partner-commissions")).
		Task(filament.MapScreen("partner-access", "customers").Label("Customer access").Cell(2, 0)).
		Task(filament.MapScreen("partner-transfers", "customers").Label("Take over a customer").Cell(0, 1).
			LeadsTo("partner-customers")).
		// the reseller sells at its own prices, the platform bills
		Task(filament.MapScreen("your-prices", "prices").Label("My selling prices").LeadsTo("customer-prices")).
		Task(filament.MapScreen("customer-prices", "prices").Label("Customer prices").LeadsTo("partner-money")).
		// the reseller buys from its supplier and bills its customers
		Task(filament.MapScreen("my-prices", "prices").Label("My prices").LeadsTo("customer-invoices")).
		Task(filament.MapScreen("customer-invoices", "prices").Label("Customer invoices")).
		Task(filament.MapScreen("partner-statements", "earnings").Label("Bills").LeadsTo("partner-payment")).
		Task(filament.MapScreen("partner-payment", "earnings").Label("How I pay")).
		Task(filament.MapScreen("partner-money", "earnings").Label("Money").LeadsTo("partner-commissions")).
		Task(filament.MapScreen("partner-commissions", "earnings").Label("Earnings").LeadsTo("partner-payouts")).
		Task(filament.MapScreen("partner-payouts", "earnings").Label("Payouts").LeadsTo("partner-statement")).
		Task(filament.MapScreen("partner-statement", "earnings").Label("Statement")).
		Task(filament.MapScreen("partner-payout-account", "earnings").Label("Where I'm paid").Feeds("partner-payouts"))
	addProgram(m, filament.MapBlock("program", "My program").At(3, 0).Span(1, 2), true)
	return m
}

// DistributorMap is the workflow map of the distributor panel: every screen
// by its slug.
func DistributorMap() *filament.WorkflowMap {
	m := newPartnerMap().
		Block(filament.MapBlock("resellers", "Resellers").At(0, 0).Span(3, 1).Icon("building-storefront")).
		Block(filament.MapBlock("earnings", "Earnings & bills").At(0, 1).Span(3, 1).Icon("banknotes")).
		Task(filament.MapScreen("partner-price-lists", "resellers").Label("Price lists").LeadsTo("my-resellers")).
		Task(filament.MapScreen("my-resellers", "resellers").Label("My resellers").LeadsTo("reseller-statements", "partner-commissions")).
		Task(filament.MapScreen("reseller-statements", "resellers").Label("Reseller statements")).
		Task(filament.MapScreen("partner-commissions", "earnings").Label("Commissions").Cell(0, 0).LeadsTo("partner-payouts")).
		Task(filament.MapScreen("partner-payouts", "earnings").Label("Payouts").Cell(1, 0)).
		Task(filament.MapScreen("partner-payout-account", "earnings").Label("Where I'm paid").Cell(2, 0).Feeds("partner-payouts")).
		Task(filament.MapScreen("partner-statements", "earnings").Label("Bills").Cell(0, 1).LeadsTo("partner-payment")).
		Task(filament.MapScreen("partner-payment", "earnings").Label("How I pay").Cell(1, 1))
	addProgram(m, filament.MapBlock("program", "My program").At(3, 0).Span(1, 2), true)
	return m
}
