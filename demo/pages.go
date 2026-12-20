package main

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"log"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/golaravel/gofilament-saas/saas"
	gcontext "github.com/golaravel/golaravel/pkg/context"
	"github.com/golaravel/golaravel/pkg/middleware"
	"github.com/golaravel/golaravel/pkg/payment"
	"github.com/golaravel/golaravel/pkg/router"
)

// maxTrySignups caps "Try a sign-up" per App, so the form can't be used to
// flood the demo with customers between resets.
const maxTrySignups = 50

// maxTrySignupsPerIP caps one client address's sign-ups per App, so one
// visitor can't use up the 50 for everyone else.
const maxTrySignupsPerIP = 5

// tryCounter counts the sign-ups of one App, in all and per client
// address. Attempts that get a slot count, failed or not, so tenant names
// (try-<n>) are never reused; refused ones count nowhere.
type tryCounter struct {
	mu   sync.Mutex
	n    int
	byIP map[string]int
}

// Why next refuses a sign-up.
const (
	tryFull        = iota + 1 // the App's 50 are used
	tryAddressFull            // this address's 5 are used
)

// next takes the next sign-up number for a client address, or 0 and why
// when a cap is reached.
func (t *tryCounter) next(ip string) (int, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.n >= maxTrySignups {
		return 0, tryFull
	}
	if t.byIP[ip] >= maxTrySignupsPerIP {
		return 0, tryAddressFull
	}
	if t.byIP == nil {
		t.byIP = map[string]int{}
	}
	t.byIP[ip]++
	t.n++
	return t.n, 0
}

// taken is how many sign-up slots are used.
func (t *tryCounter) taken() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.n
}

// routes adds the start page, the sign-up form, the onboarding stand-in and
// the reset countdown. The two forms are protected by golaravel's CSRF
// middleware (double-submit cookie: it needs no session), on these routes
// only: the panels' API and the payment webhooks keep their own rules.
func (a *App) routes(r *router.Router) {
	csrf := middleware.CSRF()
	r.GET("/", csrf, a.startPage)
	r.POST("/demo/signup", csrf, a.signup)
	r.GET("/demo/onboard", csrf, a.onboardPage)
	r.POST("/demo/onboard", csrf, a.onboard)
	r.GET("/demo/status", func(c *gcontext.Context) error {
		now := a.clock.Now()
		return c.JSON(http.StatusOK, map[string]any{
			// whole minutes left, rounded up: 1 to 60
			"next_reset_minutes":  int(math.Ceil(nextReset(now).Sub(now).Minutes())),
			"reset_every_minutes": int(resetEvery.Minutes()),
		})
	})
}

// seatBlurbs say what each seat will see after signing in.
var seatBlurbs = map[string]string{
	"platform":    "Run Cloudly itself: plans, customers, invoices, partners and payouts.",
	"owner":       "A customer on the Starter plan, billed directly by Cloudly.",
	"client":      "A customer that StackShop, a reseller, bills and supports.",
	"agent":       "An agent that earns commission on customers it refers.",
	"reseller":    "A reseller that sells, bills and supports its own customers.",
	"distributor": "A distributor with its own network of resellers.",
}

var signupPlans = []struct{ Key, Name string }{{"starter", "Starter"}, {"team", "Team"}, {"business", "Business"}}

type seatLink struct{ Name, Path, Blurb string }

type pageData struct {
	Brand, Password          string
	Seats                    []seatLink
	Plans                    []struct{ Key, Name string }
	Token                    string
	Max                      int
	Message                  string // result page text
	Partner, Account, Return string // onboarding page
	Full                     bool
}

func (a *App) data(c *gcontext.Context) pageData {
	d := pageData{Brand: brand, Password: demoPassword, Plans: signupPlans, Token: middleware.Token(c), Max: maxTrySignups}
	for _, s := range Seats {
		d.Seats = append(d.Seats, seatLink{Name: s.Name, Path: "/" + s.Panel + "/", Blurb: seatBlurbs[s.Key]})
	}
	return d
}

func render(c *gcontext.Context, status int, t *template.Template, d pageData) error {
	var b strings.Builder
	if err := t.Execute(&b, d); err != nil {
		return c.String(http.StatusInternalServerError, "The page could not be shown.")
	}
	c.SetHeader("Cache-Control", "no-store")
	return c.HTML(status, b.String())
}

func (a *App) startPage(c *gcontext.Context) error {
	return render(c, http.StatusOK, startTmpl, a.data(c))
}

// resetLine is "HH:00 UTC", the next hourly reset.
func (a *App) resetLine() string { return nextReset(a.clock.Now()).UTC().Format("15:04") + " UTC" }

// signup creates a customer, credits the visitor's referral (if any),
// subscribes it monthly and pays the first invoice with the test card.
func (a *App) signup(c *gcontext.Context) error {
	company := strings.TrimSpace(c.FormValue("company"))
	planKey := c.FormValue("plan")
	d := a.data(c)
	if n := utf8.RuneCountInString(company); n < 1 || n > 60 {
		d.Message = "Enter a company name of 1 to 60 characters."
		return render(c, http.StatusUnprocessableEntity, resultTmpl, d)
	}
	known := false
	for _, p := range signupPlans {
		known = known || p.Key == planKey
	}
	if !known {
		d.Message = "Pick one of the plans: Starter, Team or Business."
		return render(c, http.StatusUnprocessableEntity, resultTmpl, d)
	}
	// the price first: a plan that can't be had uses no slot and makes
	// no customer
	price, err := a.monthlyPrice(c.Context(), planKey)
	if errors.Is(err, errNoPrice) {
		d.Message = "The " + planName(planKey) + " plan can't be signed up for right now. Pick another plan."
		return render(c, http.StatusUnprocessableEntity, resultTmpl, d)
	} else if err != nil {
		log.Printf("demo: sign-up failed: %v", err)
		d.Message = "The sign-up could not be completed. Try again in a moment."
		return render(c, http.StatusInternalServerError, resultTmpl, d)
	}
	n, why := a.tries.next(clientIP(c.Request))
	switch why {
	case tryFull:
		d.Message = "The demo is full for this hour; it resets at " + a.resetLine() + "."
		return render(c, http.StatusTooManyRequests, resultTmpl, d)
	case tryAddressFull:
		d.Message = fmt.Sprintf("Your address has made %d sign-ups this hour, the most the demo allows. It resets at %s.", maxTrySignupsPerIP, a.resetLine())
		return render(c, http.StatusTooManyRequests, resultTmpl, d)
	}
	credited, err := a.trySignup(c.Context(), c.Request, n, company, price)
	if err != nil {
		log.Printf("demo: sign-up failed: %v", err)
		d.Message = "The sign-up could not be completed. Try again in a moment."
		return render(c, http.StatusInternalServerError, resultTmpl, d)
	}
	if credited != "" {
		d.Message = fmt.Sprintf("Signed up %s. Credited to %s's referral link: a commission is now on hold.", company, credited)
	} else {
		d.Message = fmt.Sprintf("Signed up %s. No referral link was used, so no partner was credited.", company)
	}
	return render(c, http.StatusOK, resultTmpl, d)
}

// trySignup does the work of one sign-up and returns the credited
// partner's first name ("" when nobody was credited).
func (a *App) trySignup(ctx context.Context, r *http.Request, n int, company string, price *saas.Price) (string, error) {
	tenant := a.names.customer(fmt.Sprintf("try-%d", n))
	cust, err := a.Billing.EnsureCustomer(ctx, saas.Customer{TenantID: tenant, Name: company,
		Email: "owner@" + tenant + ".test", Country: "US", Currency: "USD"})
	if err != nil {
		return "", err
	}
	credited := ""
	if att, err := a.Partners.AttributeHTTP(ctx, r, tenant, ""); err == nil {
		credited = "the partner"
		if p, err := a.Partners.Partner(ctx, att.PartnerID); err == nil {
			if first, _, _ := strings.Cut(strings.TrimSpace(p.Contact), " "); first != "" {
				credited = first
			}
		}
	} // no cookie, or a stale or disabled code: signs up without credit
	if _, err := a.Billing.Subscribe(ctx, cust.ID, saas.SubscribeRequest{PriceID: price.ID, TrialDays: noTrial}); err != nil {
		return "", err
	}
	// Pay the first invoice with the test card: saving it charges the
	// incomplete subscription's invoice.
	pm, _, err := a.Billing.SaveCard(ctx, cust.ID, "test", "/", "/")
	if err != nil {
		return "", err
	}
	hook, err := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	if err != nil {
		return "", err
	}
	if _, err := a.Payments.HandleWebhook(ctx, "test", hook, payment.TestWebhookBody(testGatewaySecret, pm.GatewayRef, "pay")); err != nil {
		return "", err
	}
	return credited, nil
}

// errNoPrice: the plan has no monthly USD price that can be chosen.
var errNoPrice = errors.New("no price to sign up with")

// monthlyPrice is a plan's monthly USD price that new subscribers can
// have: the plan and the price not archived.
func (a *App) monthlyPrice(ctx context.Context, planKey string) (*saas.Price, error) {
	plans, err := a.Billing.Plans(ctx)
	if err != nil {
		return nil, err
	}
	for _, p := range plans {
		if p.Key != planKey || p.Archived {
			continue
		}
		prices, err := a.Billing.Prices(ctx, p.ID)
		if err != nil {
			return nil, err
		}
		for _, pr := range prices {
			if pr.Interval == saas.Monthly && pr.Currency == "USD" && !pr.Archived {
				return pr, nil
			}
		}
	}
	return nil, fmt.Errorf("%w: plan %q", errNoPrice, planKey)
}

// planName is a sign-up plan's name.
func planName(key string) string {
	for _, p := range signupPlans {
		if p.Key == key {
			return p.Name
		}
	}
	return key
}

// safeReturn is where the onboarding stand-in may send the visitor back:
// a path on this host ("/x"), never a scheme or "//host".
func safeReturn(u string) string {
	if !strings.HasPrefix(u, "/") || strings.HasPrefix(u, "//") || strings.Contains(u, "\\") {
		return "/"
	}
	for i := 0; i < len(u); i++ { // browsers drop tabs and newlines inside URLs
		if u[i] < 0x20 || u[i] == 0x7f {
			return "/"
		}
	}
	if p, err := url.Parse(u); err != nil || p.Scheme != "" || p.Host != "" {
		return "/"
	}
	return u
}

// onboardingReturn is the payment manager's route a gateway sends a
// recipient back to; the test driver's "onboarding link" is that route.
var onboardingReturn = regexp.MustCompile(`^/payments/payout-accounts/([^/]+)/return$`)

// interceptOnboarding sends a visit to a payout account's return route (the
// test driver's stand-in for the gateway's hosted onboarding) to
// /demo/onboard first. "Complete setup" goes on to the same route marked
// ?via=demo, which the payment manager's own handler then serves: it syncs
// the account and sends the visitor on.
func interceptOnboarding(c *gcontext.Context) error {
	if c.Request.Method == http.MethodGet && c.Request.URL.Query().Get("via") != "demo" {
		if m := onboardingReturn.FindStringSubmatch(c.Request.URL.Path); m != nil {
			back := c.Request.URL.Path + "?via=demo"
			c.Abort()
			return c.Redirect(http.StatusSeeOther, "/demo/onboard?"+url.Values{"account": {m[1]}, "return": {back}}.Encode())
		}
	}
	return c.Next()
}

// onboardingAccount finds the payout account of a partner, or by its ID.
func (a *App) onboardingAccount(ctx context.Context, partnerID, accountID string) (*payment.PayoutAccount, error) {
	if accountID != "" {
		return a.Payments.PayoutAccount(payment.ForPlatform(ctx), accountID)
	}
	return a.Partners.PayoutAccountOf(ctx, partnerID)
}

func (a *App) onboardPage(c *gcontext.Context) error {
	q := c.Request.URL.Query()
	d := a.data(c)
	d.Partner, d.Account, d.Return = q.Get("partner"), q.Get("account"), safeReturn(q.Get("return"))
	if _, err := a.onboardingAccount(c.Context(), d.Partner, d.Account); err != nil {
		d.Message = "There is no payout account to set up here."
		return render(c, http.StatusNotFound, resultTmpl, d)
	}
	return render(c, http.StatusOK, onboardTmpl, d)
}

// onboard finishes the test payout account's setup the way a gateway's
// hosted onboarding would: it opens the onboarding (which the test driver
// counts as finished), reads the account's status again, and sends the
// visitor back.
func (a *App) onboard(c *gcontext.Context) error {
	id, account, back := c.FormValue("partner"), c.FormValue("account"), safeReturn(c.FormValue("return"))
	ctx := c.Context()
	if account != "" {
		// From the panel's link: the account is opened and read again here;
		// the marked return route then sends the visitor on.
		if _, err := a.onboardingAccount(ctx, "", account); err != nil {
			d := a.data(c)
			d.Message = "There is no payout account to set up here."
			return render(c, http.StatusNotFound, resultTmpl, d)
		}
		pctx := payment.ForPlatform(ctx)
		if _, err := a.Payments.PayoutOnboardingLink(pctx, account, ""); err != nil {
			log.Printf("demo: onboarding %s failed: %v", account, err)
			return c.String(http.StatusBadGateway, "The onboarding could not be completed. Try again in a moment.")
		}
		return c.Redirect(http.StatusSeeOther, back)
	}
	if _, err := a.Partners.PayoutAccountOf(ctx, id); err != nil {
		d := a.data(c)
		d.Message = "There is no payout account to set up here."
		return render(c, http.StatusNotFound, resultTmpl, d)
	}
	if _, err := a.Partners.PayoutOnboardingLink(ctx, id, ""); err != nil {
		log.Printf("demo: onboarding %s failed: %v", id, err)
		return c.String(http.StatusBadGateway, "The onboarding could not be completed. Try again in a moment.")
	}
	if _, err := a.Partners.SyncPayoutAccount(ctx, id); err != nil {
		log.Printf("demo: payout account sync %s failed: %v", id, err)
		return c.String(http.StatusBadGateway, "The onboarding could not be completed. Try again in a moment.")
	}
	return c.Redirect(http.StatusSeeOther, back)
}

const pageHead = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Brand}} · live demo</title><meta name="robots" content="noindex">
<style>
:root{color-scheme:light dark;--bg:#f7f8fa;--card:#fff;--text:#111827;--muted:#4b5563;--line:#e5e7eb;--accent:#4f46e5}
@media (prefers-color-scheme:dark){:root{--bg:#0b0f17;--card:#141a26;--text:#e8ebf2;--muted:#9aa3b5;--line:#232a38;--accent:#818cf8}}
*{box-sizing:border-box}body{margin:0;background:var(--bg);color:var(--text);font:16px/1.6 system-ui,-apple-system,"Segoe UI",sans-serif}
main{max-width:760px;margin:0 auto;padding:48px 16px}h1{font-size:clamp(28px,5vw,40px);line-height:1.15;margin:8px 0 12px}
h2{font-size:20px;margin:0 0 8px}.lead{color:var(--muted);margin:0 0 24px}.tag{font-size:12px;font-weight:600;letter-spacing:.04em;text-transform:uppercase;color:var(--accent)}
.seats{list-style:none;margin:0 0 24px;padding:0;display:grid;gap:10px}.seats a{display:block;padding:14px 18px;border:1px solid var(--line);border-radius:12px;background:var(--card);color:var(--text);text-decoration:none}
.seats a:hover{border-color:var(--accent)}.seats strong{display:block}.seats span,.muted{color:var(--muted);font-size:14px}
.card{margin-top:28px;padding:18px 20px;border:1px solid var(--line);border-radius:12px;background:var(--card)}
label{display:block;margin:12px 0 4px;font-weight:600;font-size:14px}input,select{width:100%;padding:10px 12px;border:1px solid var(--line);border-radius:8px;font:inherit;background:var(--bg);color:var(--text)}
button,.btn{display:inline-block;margin-top:16px;padding:11px 20px;border:0;border-radius:10px;background:var(--accent);color:#fff;font:inherit;font-weight:600;text-decoration:none;cursor:pointer}
code{font-size:13px}a{color:var(--accent)}
</style></head><body><main>`

const pageFoot = `</main></body></html>`

var startTmpl = template.Must(template.New("start").Parse(pageHead + `
<span class="tag">Live demo</span>
<h1>{{.Brand}}</h1>
<p class="lead">{{.Brand}} is a pretend subscription business, to show how plans, billing and partner commissions fit together. Sign in as someone below and look around.</p>
<h2>Sign in as</h2>
<ul class="seats">{{range .Seats}}
<li><a href="{{.Path}}"><strong>{{.Name}}</strong><span>{{.Blurb}}</span></a></li>{{end}}
</ul>
<p class="muted">Each login is one click on its sign-in screen (the password, if asked, is <code>{{.Password}}</code>). Sample data resets every hour. Nothing is real: no email is sent and no money moves.</p>
<div class="card">
<h2>Try a sign-up</h2>
<p class="muted">Sign up a pretend company and pay its first invoice with the test card. To see a partner credited, open Ari's referral link from the Agent panel first, then come back here.</p>
<form method="post" action="/demo/signup">
<input type="hidden" name="_token" value="{{.Token}}">
<label for="company">Company name</label>
<input id="company" name="company" required maxlength="60" placeholder="Acme Rockets">
<label for="plan">Plan</label>
<select id="plan" name="plan">{{range .Plans}}<option value="{{.Key}}">{{.Name}}</option>{{end}}</select>
<button type="submit">Sign up</button>
</form>
</div>` + pageFoot))

var resultTmpl = template.Must(template.New("result").Parse(pageHead + `
<span class="tag">{{.Brand}} demo</span>
<h1>{{.Message}}</h1>
<p><a class="btn" href="/">Back to the start</a></p>` + pageFoot))

var onboardTmpl = template.Must(template.New("onboard").Parse(pageHead + `
<span class="tag">Test payment gateway</span>
<h1>Set up your payout account</h1>
<p class="lead">This page stands in for a payment gateway's hosted onboarding (identity and bank details). Nothing is asked and nothing is stored.</p>
<form method="post" action="/demo/onboard">
<input type="hidden" name="_token" value="{{.Token}}">
<input type="hidden" name="partner" value="{{.Partner}}">
<input type="hidden" name="account" value="{{.Account}}">
<input type="hidden" name="return" value="{{.Return}}">
<button type="submit">Complete setup</button>
</form>` + pageFoot))
