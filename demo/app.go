package main

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/golaravel/gofilament-affiliates/partnerpanels"
	"github.com/golaravel/gofilament-affiliates/partners"
	"github.com/golaravel/gofilament-saas/panels"
	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/widgets"
	gcontext "github.com/hmmdlthf/golaravel/pkg/context"
	"github.com/hmmdlthf/golaravel/pkg/events"
	"github.com/hmmdlthf/golaravel/pkg/golaravel"
	"github.com/hmmdlthf/golaravel/pkg/invoice"
	"github.com/hmmdlthf/golaravel/pkg/ledger"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

const brand = "Cloudly"

// testGatewaySecret signs the test gateway's notifications; the sign-up
// flow sends its own "card saved" notification with it. A real app reads
// its webhook secret from the environment. A constant is fine here: the
// gateway is golaravel's test driver, so a forged notification does no
// more than the test card anyone may use.
const testGatewaySecret = "demo"

// errNoDNS is what "Verify domain" answers: the demo looks nothing up.
var errNoDNS = errors.New("Domains can't be verified in the demo.")

// App is one generation of the demo: its managers and the handler over
// them. The hourly reset builds a new one.
type App struct {
	Handler  http.Handler
	Billing  *saas.Billing
	Partners *partners.Manager
	Payments *payment.Manager

	clock *clock
	names *tenantNamer
	tries tryCounter
}

// clock is the managers' clock. While the seed runs it is set by hand, to
// replay a few months of history; after that it runs on from the Build's
// now.
type clock struct {
	mu    sync.Mutex
	base  time.Time // the Build's now
	start time.Time // wall time when the clock started running
	fixed time.Time // set while seeding
}

func newClock(now time.Time) *clock { return &clock{base: now, start: time.Now()} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.fixed.IsZero() {
		return c.fixed
	}
	return c.base.Add(time.Since(c.start))
}

// set holds the clock at t.
func (c *clock) set(t time.Time) {
	c.mu.Lock()
	c.fixed = t
	c.mu.Unlock()
}

// run lets the clock go on from the Build's now.
func (c *clock) run() {
	c.mu.Lock()
	c.fixed, c.start = time.Time{}, time.Now()
	c.mu.Unlock()
}

// defaultBaseURL is the address links point at when DEMO_BASE_URL is not
// set. The deploy workflow sets it at build time (-X main.defaultBaseURL=...).
var defaultBaseURL = "http://localhost:8080"

// publicURL is the demo's public address: DEMO_BASE_URL if set, else
// defaultBaseURL.
func publicURL() string {
	if u := os.Getenv("DEMO_BASE_URL"); u != "" {
		return u
	}
	return defaultBaseURL
}

// Build wires the billing and partner managers on in-memory stores with
// golaravel's test payment driver, registers the five panels, seeds the
// data and returns the app behind the sandbox. flutter is the embedded
// Flutter build, or nil.
func Build(now time.Time, flutter fs.FS) (*App, error) {
	ctx := context.Background()
	baseURL := publicURL()
	// brand uploads go to the process's temporary folder, emptied here:
	// nothing uploaded outlives the hour
	if err := setupUploads(); err != nil {
		return nil, err
	}
	resetUploads()

	clk := newClock(now)
	clk.set(now)
	ev := events.NewDispatcher()
	reg := payment.NewRegistry()
	reg.Register(payment.TestDriver())
	pay := payment.NewManager(payment.Options{Registry: reg, BaseURL: baseURL, Events: ev})
	if err := pay.SaveGateway(ctx, &payment.GatewayConfig{ID: "test", Driver: "test", Name: "Test cards", Enabled: true,
		Settings: map[string]string{"signing_secret": testGatewaySecret}}); err != nil {
		return nil, err
	}
	inv := invoice.New(invoice.Options{Events: ev, Now: clk.Now})
	iss, err := inv.SaveIssuer(ctx, &invoice.Issuer{Party: invoice.Party{Name: "Cloudly Inc."}})
	if err != nil {
		return nil, err
	}
	// Customers come back to their panel after saving a card or paying.
	// The link keys (here and for partners) are constants where a real app
	// reads them from the environment. Acceptable in the demo: the seats
	// are public anyway, a forged link opens only pretend invoices paid
	// with the test card, and a delegation token still needs a live
	// access grant.
	billing, err := saas.New(saas.Options{Store: saas.NewMemoryStore(), Payments: pay, Invoices: inv, IssuerID: iss.ID,
		GatewayID: "test", Events: ev, Now: clk.Now, LinkKey: []byte("demo-billing-links"), BaseURL: baseURL,
		ReturnURL: func(*saas.Customer) string { return baseURL + "/app/" }})
	if err != nil {
		return nil, err
	}
	names := newTenantNamer()
	// LinkKey: a constant, see the billing link key above.
	pm, err := partners.New(partners.Options{Store: partners.NewMemoryStore(),
		Config:  partners.Config{Agents: true, Resellers: true, Distributors: true},
		LinkKey: []byte("demo-partner-links"), BrandDisk: brandDisk, Billing: billing, Ledger: ledger.New(ledger.Options{Now: clk.Now}), Events: ev, BaseURL: baseURL, Now: clk.Now,
		// the demo sends nothing outward: no DNS lookups for "Verify domain"
		LookupTXT:       func(context.Context, string) ([]string, error) { return nil, errNoDNS },
		ProvisionTenant: func(_ context.Context, p *partners.Partner) (string, error) { return partnerTenant(p), nil },
		ProvisionCustomer: func(_ context.Context, _ *partners.Partner, c partners.NewCustomer) (string, error) {
			return names.customer(c.Name), nil
		}})
	if err != nil {
		return nil, err
	}

	// panel builds one panel with the demo logins; Tenancy only where the
	// seat has a tenant.
	panel := func(id string, tenancy bool) *filament.Panel {
		p := filament.NewPanel(id).Path("/" + id).BrandName(brand).Login().
			AuthValidator(seatAuth(id)).TokenValidator(seatToken(id))
		if tenancy {
			p.Tenancy(seatTenants(id))
		}
		if flutter != nil {
			p.FlutterFS(flutter)
		}
		return p
	}

	platform := panel("platform", false)
	panels.Admin(platform, billing)
	partnerpanels.PartnersAdmin(platform, pm)

	// The customers' panel: partners may be granted access (DelegatedAccess
	// needs Roles on the panel).
	customers := panel("app", true)
	roles := filament.NewMemoryRoleStore()
	_ = roles.SaveRole(ctx, filament.RoleDef{Name: "owner", Label: "Owner", Permissions: []string{"*"}})
	for _, s := range Seats {
		if s.Panel == "app" {
			_ = roles.AddBinding(ctx, filament.RoleBinding{UserID: s.Email, Role: "owner", Panel: filament.AnyScope, Tenant: filament.AnyScope})
		}
	}
	customers.Roles(roles)
	panels.Customer(customers, billing)
	customers.Widgets(customerDashboard(billing))
	partnerpanels.CustomerPartner(customers, pm)
	partnerpanels.WhiteLabel(customers, pm)
	open := partnerpanels.DelegatedAccess(customers, pm, partnerpanels.DelegatedAccessOptions{ReturnURL: "/reseller"})

	agent := panel("agent", true)
	partnerpanels.Agent(agent, pm)
	reseller := panel("reseller", true)
	partnerpanels.Reseller(reseller, pm, partnerpanels.AgentOptions{OpenCustomer: open})
	partnerpanels.WhiteLabel(reseller, pm, partnerpanels.WhiteLabelOptions{Partners: true})
	distributor := panel("distributor", true)
	partnerpanels.Distributor(distributor, pm)

	eng := golaravel.New()
	eng.Router.Use(pm.TrackReferrals, interceptOnboarding)
	pay.Routes(eng.Router)
	billing.Routes(eng.Router)
	pm.Routes(eng.Router)
	serveUploads(eng.Router)
	eng.GET("/healthz", func(c *gcontext.Context) error { return c.String(http.StatusOK, "ok") })
	a := &App{Billing: billing, Partners: pm, Payments: pay, clock: clk, names: names}
	a.routes(eng.Router)
	for _, p := range []*filament.Panel{platform, customers, agent, reseller, distributor} {
		if err := p.Register(eng); err != nil {
			return nil, err
		}
	}

	a.Handler = sandbox(eng)
	if err := Seed(ctx, a, now); err != nil {
		return nil, err
	}
	clk.run()
	return a, nil
}

// customerDashboard is the customers' landing screen: the plan, its state,
// when it renews or ends, and what the customer owes.
func customerDashboard(b *saas.Billing) *widgets.StatsOverviewWidget {
	return widgets.NewStatsOverviewWidget(func(ctx *filament.Context) []widgets.Stat {
		c, tenant := ctx.GoContext(), ctx.Tenant()
		if tenant == "" {
			return nil
		}
		plan, state, when, whenLabel := "No plan", "Choose one under Subscription", "–", "Renews"
		billedTo := ""
		if s, err := b.LiveSubscription(c, tenant); err == nil && s != nil {
			if p, err := b.Plan(c, s.PlanID); err == nil {
				plan = p.Name
			}
			billedTo = s.BilledTo
			state = map[saas.Status]string{saas.Trialing: "Trial", saas.Active: "Active", saas.PastDue: "Past due"}[s.Status]
			end := s.CurrentPeriodEnd
			switch {
			case s.Status == saas.Trialing && !s.TrialEnd.IsZero():
				whenLabel, end = "Trial ends", s.TrialEnd
			case s.CancelAtPeriodEnd:
				whenLabel = "Ends"
			}
			if !end.IsZero() {
				when = end.Format("2006-01-02")
			}
		}
		due, open := map[string]int64{}, 0
		list, _, _ := b.Invoices().Invoices(saas.InvoiceContext(c), invoice.Query{CustomerID: tenant, Kind: invoice.KindInvoice,
			Status: invoice.Open, Limit: 100})
		for _, inv := range list {
			due[inv.Currency] += inv.AmountDue
			open++
		}
		dueText, dueNote, dueColor := "None", "Nothing to pay", "success"
		if open > 0 {
			var parts []string
			for cur, amt := range due {
				parts = append(parts, payment.FormatMoney(amt, cur))
			}
			sort.Strings(parts)
			dueText, dueNote, dueColor = strings.Join(parts, ", "), strconv.Itoa(open)+" open invoice(s), under Invoices", "danger"
		} else if billedTo != "" {
			dueNote = "Your partner bills you"
		}
		stateColor := "success"
		if state == "Past due" {
			stateColor = "danger"
		}
		return []widgets.Stat{
			*widgets.NewStat("Plan", plan).Description(state).Color(stateColor),
			*widgets.NewStat(whenLabel, when).Description("Your current period").Color("info"),
			*widgets.NewStat("Amount due", dueText).Description(dueNote).Color(dueColor),
		}
	}).Span(3).Key("customer-plan")
}

// slug lowercases a name into letters, digits and single hyphens.
func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	return strings.TrimSuffix(b.String(), "-")
}

// partnerTenant is a partner's tenant: the seat's fixed one when the
// partner's email is a seat's (the partners manager picks its own IDs),
// else "org-" + its ID.
func partnerTenant(p *partners.Partner) string {
	for _, s := range Seats {
		if s.Tenant != "" && strings.EqualFold(s.Email, p.Email) {
			return s.Tenant
		}
	}
	return "org-" + p.ID
}

// tenantNamer hands out customer tenants: stable from the name, never a
// seat's tenant and never one already handed out by this App.
type tenantNamer struct {
	mu   sync.Mutex
	used map[string]bool
}

func newTenantNamer() *tenantNamer {
	n := &tenantNamer{used: map[string]bool{}}
	for _, s := range Seats {
		n.used[s.Tenant] = true
	}
	return n
}

func (n *tenantNamer) customer(name string) string {
	n.mu.Lock()
	defer n.mu.Unlock()
	base := slug(name)
	if base == "" {
		base = "customer"
	}
	id := base
	for i := 2; n.used[id]; i++ {
		id = base + "-" + strconv.Itoa(i)
	}
	n.used[id] = true
	return id
}
