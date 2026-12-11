package panels

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/treebill"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	gcontext "github.com/golaravel/golaravel/pkg/context"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/payment"
	"github.com/golaravel/golaravel/pkg/router"
	"github.com/golaravel/golaravel/pkg/storage"
)

// TreeBillingOptions configure TreeBilling. A nil permission function
// denies; a nil TenantOf means ctx.Tenant().
type TreeBillingOptions struct {
	TenantOf       func(ctx *filament.Context) (tenant string, ok bool)       // the account the user is working in
	NameOf         func(ctx context.Context, tenant string) string            // display name; default the id
	Children       func(ctx context.Context, tenant string) ([]string, error) // payers this tenant may bill
	CanIssue       func(ctx *filament.Context) bool                           // may manage agreements, charges and proofs as issuer
	CanEditProfile func(ctx *filament.Context) bool
	CanPay         func(ctx *filament.Context) bool // may upload proofs for the tenant's bills
	// NavigationGroup of the screens; default Group.
	NavigationGroup string

	// LinkKey signs the PDF and proof download links; without it the
	// download actions are hidden. BaseURL and RoutePrefix (default
	// "/tree-billing") say where TreeBillingRoutes is mounted.
	LinkKey     []byte
	BaseURL     string
	RoutePrefix string
}

// TreeBillingResources are the screens TreeBilling adds.
type TreeBillingResources struct {
	Profile    *filament.BaseResource[*TreeProfileRow]
	Agreements *filament.BaseResource[*TreeAgreementRow]
	Charges    *filament.BaseResource[*TreeChargeRow]
	Issued     *filament.BaseResource[*TreeInvoiceRow]
	Bills      *filament.BaseResource[*TreeBillRow]
	Usage      *filament.BaseResource[*TreeUsageRow]
}

type treeUI struct {
	b *treebill.Billing
	o TreeBillingOptions
}

// TreeBilling adds the tree billing screens to a panel: the account's
// billing profile, its agreements (as issuer and as payer), one-off charges,
// the invoices it issued, the bills it pays, and its usage. Every row action
// re-checks, on the server, that the row's issuer or payer is the tenant the
// user is working in. Mount TreeBillingRoutes for the PDF and proof downloads.
func TreeBilling(p *filament.Panel, b *treebill.Billing, o TreeBillingOptions) TreeBillingResources {
	if o.NavigationGroup == "" {
		o.NavigationGroup = Group
	}
	u := &treeUI{b: b, o: o}
	r := TreeBillingResources{Profile: u.profile(), Agreements: u.agreements(), Charges: u.charges(), Issued: u.issued(),
		Bills: u.bills(), Usage: u.usage()}
	p.Resource(r.Profile).Resource(r.Agreements).Resource(r.Charges).Resource(r.Issued).Resource(r.Bills).Resource(r.Usage)
	return r
}

// ---- helpers -----------------------------------------------------------------------------

var errTreeNotFound = errors.New("record not found")

func (u *treeUI) tenant(c *filament.Context) (string, bool) {
	if c == nil {
		return "", false
	}
	if u.o.TenantOf == nil {
		t := c.Tenant()
		return t, t != ""
	}
	t, ok := u.o.TenantOf(c)
	return t, ok && t != ""
}

func (u *treeUI) canIssue(c *filament.Context) bool {
	_, ok := u.tenant(c)
	return ok && u.o.CanIssue != nil && u.o.CanIssue(c)
}

func (u *treeUI) canPay(c *filament.Context) bool {
	_, ok := u.tenant(c)
	return ok && u.o.CanPay != nil && u.o.CanPay(c)
}

func (u *treeUI) canEditProfile(c *filament.Context) bool {
	_, ok := u.tenant(c)
	return ok && u.o.CanEditProfile != nil && u.o.CanEditProfile(c)
}

func (u *treeUI) hasTenant(c *filament.Context) bool { _, ok := u.tenant(c); return ok }

// name resolves display names once per call.
func (u *treeUI) namer(ctx context.Context) func(string) string {
	seen := map[string]string{}
	return func(t string) string {
		if n, ok := seen[t]; ok {
			return n
		}
		n := t
		if u.o.NameOf != nil {
			if v := strings.TrimSpace(u.o.NameOf(ctx, t)); v != "" {
				n = v
			}
		}
		seen[t] = n
		return n
	}
}

func (u *treeUI) isChild(ctx context.Context, tenant, payer string) (bool, error) {
	if u.o.Children == nil || payer == "" || payer == tenant {
		return false, nil
	}
	kids, err := u.o.Children(ctx, tenant)
	if err != nil {
		return false, err
	}
	for _, k := range kids {
		if k == payer {
			return true, nil
		}
	}
	return false, nil
}

func (u *treeUI) childOptions(ctx context.Context) []forms.Option {
	c := filament.FromContext(ctx)
	t, ok := u.tenant(c)
	if !ok || u.o.Children == nil {
		return nil
	}
	kids, err := u.o.Children(ctx, t)
	if err != nil {
		return nil
	}
	name := u.namer(ctx)
	out := make([]forms.Option, 0, len(kids))
	for _, k := range kids {
		out = append(out, forms.Option{Value: k, Label: name(k)})
	}
	return out
}

// tbErr turns a treebill error into one the screens show.
func tbErr(field string, err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, treebill.ErrNotFound):
		return errTreeNotFound
	case errors.Is(err, treebill.ErrInvalid), errors.Is(err, treebill.ErrNoProfile), errors.Is(err, treebill.ErrNotParent),
		errors.Is(err, treebill.ErrCurrencyLocked):
		msg := strings.TrimPrefix(err.Error(), "treebill: invalid: ")
		msg = strings.TrimPrefix(msg, "treebill: ")
		if field == "" {
			return errors.New(msg)
		}
		return &forms.ValidationError{Errors: map[string]string{field: msg}}
	}
	return plainErr(err)
}

func tbField(field, msg string) error {
	return &forms.ValidationError{Errors: map[string]string{field: msg}}
}

// tbMoney reads a major-unit amount ("150.00") in the currency's minor units; blank is 0.
func tbMoney(field string, v any, currency string) (int64, error) {
	s := str(v)
	if s == "" {
		return 0, nil
	}
	n, err := payment.ParseDecimal(s, currency)
	if err != nil || n < 0 {
		return 0, tbField(field, "enter an amount, e.g. 150.00")
	}
	return n, nil
}

func tbInt(field string, v any) (int, error) {
	s := str(v)
	if s == "" {
		return 0, nil
	}
	if f, ok := v.(float64); ok {
		return int(f), nil
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		return 0, tbField(field, "enter a whole number")
	}
	return n, nil
}

func tbDate(field string, v any) (treebill.Date, error) {
	s := str(v)
	if s == "" {
		return treebill.Date{}, nil
	}
	if len(s) > 10 {
		s = s[:10]
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return treebill.Date{}, tbField(field, "enter a date, e.g. 2026-12-31")
	}
	return treebill.DateOf(t), nil
}

// tbOver refuses an amount above what is due, in words the user knows.
func tbOver(t func(string) string, field string, amount, due int64, currency string) error {
	if amount > due {
		return tbField(field, fmt.Sprintf(t("that is more than the %s due"), tbMoneyText(due, currency)))
	}
	return nil
}

// tbTrans is the request's translator for a sentence's format string, found
// from a Go context; without a request it returns the key (English). Every
// sentence built from parts is translated whole, as a format key, and then
// filled in with fmt.Sprintf, so a translation can order the parts as its
// language needs.
func tbTrans(ctx context.Context) func(string) string { return tbTransC(filament.FromContext(ctx)) }

func tbTransC(c *filament.Context) func(string) string {
	return func(key string) string {
		if c == nil {
			return key
		}
		if v := c.Trans(key); v != "" {
			return v
		}
		return key
	}
}

func tbMoneyText(n int64, cur string) string { return payment.FormatMoney(n, cur) }

// ---- download links ----------------------------------------------------------------------

const treeLinkTTL = time.Hour

func (o TreeBillingOptions) prefix() string {
	if o.RoutePrefix != "" {
		return "/" + strings.Trim(o.RoutePrefix, "/")
	}
	return "/tree-billing"
}

func treeSign(key []byte, kind, id string, exp int64) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte("treebill|" + kind + "|" + id + "|" + strconv.FormatInt(exp, 10)))
	return hex.EncodeToString(m.Sum(nil))
}

// TreeBillingLink is a signed, expiring link to an invoice's printable page
// or PDF (kind "invoice", id the invoice) or to a payment proof's file (kind
// "proof", id the proof). "" when o has no LinkKey.
func TreeBillingLink(o TreeBillingOptions, kind, id string) string {
	if len(o.LinkKey) == 0 || id == "" {
		return ""
	}
	exp := time.Now().Add(treeLinkTTL).Unix()
	q := url.Values{"id": {id}, "exp": {strconv.FormatInt(exp, 10)}, "sig": {treeSign(o.LinkKey, kind, id, exp)}}
	return strings.TrimRight(o.BaseURL, "/") + o.prefix() + "/" + kind + "?" + q.Encode()
}

func treeVerify(key []byte, kind string, q url.Values) (string, bool) {
	id := q.Get("id")
	exp, err := strconv.ParseInt(q.Get("exp"), 10, 64)
	if len(key) == 0 || err != nil || id == "" || time.Now().Unix() > exp {
		return "", false
	}
	return id, hmac.Equal([]byte(q.Get("sig")), []byte(treeSign(key, kind, id, exp)))
}

// TreeBillingRoutes mounts the download links the screens give out, under
// o.RoutePrefix (default /tree-billing):
//
//	GET /tree-billing/invoice  an issued invoice, as a PDF (as printable HTML when no PDF renderer is set)
//	GET /tree-billing/proof    a payment proof's file
//
// The links are signed and expire after an hour; the screens only give them
// out for rows of the user's own tenant.
func TreeBillingRoutes(r router.RouteRegistrar, b *treebill.Billing, o TreeBillingOptions) {
	gone := func(c *gcontext.Context) error { return c.String(http.StatusNotFound, "Not found") }
	r.GET(o.prefix()+"/invoice", func(c *gcontext.Context) error {
		id, ok := treeVerify(o.LinkKey, "invoice", c.Request.URL.Query())
		if !ok {
			return gone(c)
		}
		ctx := c.Context()
		inv, err := b.Invoice(ctx, id)
		if err != nil {
			return gone(c)
		}
		var buf bytes.Buffer
		ct, ext := "application/pdf", ".pdf"
		if err := b.InvoicePDF(ctx, id, &buf); errors.Is(err, invoice.ErrNoPDF) {
			buf.Reset()
			ct, ext = "text/html; charset=utf-8", ".html"
			if err := b.InvoiceHTML(ctx, id, &buf); err != nil {
				return gone(c)
			}
		} else if err != nil {
			return gone(c)
		}
		h := c.Response.Header()
		h.Set("Content-Type", ct)
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "sandbox")
		h.Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s%s"`, safeDownloadName(inv.Number, inv.ID), ext))
		_, _ = c.Response.Write(buf.Bytes())
		return nil
	})
	r.GET(o.prefix()+"/proof", func(c *gcontext.Context) error {
		id, ok := treeVerify(o.LinkKey, "proof", c.Request.URL.Query())
		if !ok {
			return gone(c)
		}
		ctx := c.Context()
		p, err := b.Proof(ctx, id)
		if err != nil {
			return gone(c)
		}
		rd, ct, err := b.OpenProof(ctx, id)
		if err != nil {
			return gone(c)
		}
		defer rd.Close()
		h := c.Response.Header()
		h.Set("Content-Type", ct)
		h.Set("Cache-Control", "private, no-store")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "sandbox")
		h.Set("Content-Disposition", fmt.Sprintf(`inline; filename="%s"`, safeDownloadName(p.Filename, "proof")))
		_, _ = io.Copy(&c.Response, rd)
		return nil
	})
}

func safeDownloadName(name, fallback string) string {
	var sb strings.Builder
	for _, r := range name {
		if r == '-' || r == '_' || r == '.' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			sb.WriteRune(r)
		} else {
			sb.WriteByte('_')
		}
	}
	if sb.Len() == 0 {
		return fallback
	}
	return sb.String()
}

// ---- billing profile ---------------------------------------------------------------------

// TreeProfileRow is an account's billing profile as its screen shows it.
type TreeProfileRow struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Address          string `json:"address"`
	Country          string `json:"country"`
	Currency         string `json:"currency"`
	VATNumber        string `json:"vat_number"`
	VATRatePct       string `json:"vat_rate_pct"`
	TimeZone         string `json:"time_zone"`
	InvoicePrefix    string `json:"invoice_prefix"`
	PaymentTermsDays int    `json:"payment_terms_days"`
	BankName         string `json:"bank_name"`
	BankAccountName  string `json:"bank_account_name"`
	BankIBAN         string `json:"bank_iban"`
	BankSWIFT        string `json:"bank_swift"`
	WarnDays         int    `json:"warn_days"`
	BlockDays        int    `json:"block_days"`
	SuspendDays      int    `json:"suspend_days"`
	Preview          string `json:"preview"`
}

func treeProfilePreview(t func(string) string, p *treebill.Profile) string {
	var lines []string
	add := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			lines = append(lines, s)
		}
	}
	add(p.Name)
	add(p.Address)
	add(p.Country)
	if p.VATNumber != "" {
		add(fmt.Sprintf(t("VAT number: %s"), p.VATNumber))
	}
	for _, f := range []struct{ l, v string }{{"Bank", p.Bank.Bank}, {"Account name", p.Bank.AccountName}, {"IBAN", p.Bank.IBAN}, {"SWIFT", p.Bank.SWIFT}} {
		if f.v != "" {
			add(fmt.Sprintf(t("%s: %s"), t(f.l), f.v))
		}
	}
	return strings.Join(lines, "\n")
}

func treeProfileRow(t func(string) string, tenant string, p *treebill.Profile) *TreeProfileRow {
	if p == nil {
		p = &treebill.Profile{TenantID: tenant, TimeZone: "UTC", PaymentTermsDays: 14, Rules: treebill.Rules{WarnDays: 1, BlockDays: 14, SuspendDays: 30}}
	}
	return &TreeProfileRow{ID: tenant, Name: p.Name, Address: p.Address, Country: p.Country, Currency: p.Currency, VATNumber: p.VATNumber,
		VATRatePct: strings.TrimSuffix(pctText(p.VATRate), "%"), TimeZone: p.TimeZone, InvoicePrefix: p.InvoicePrefix,
		PaymentTermsDays: p.PaymentTermsDays, BankName: p.Bank.Bank, BankAccountName: p.Bank.AccountName, BankIBAN: p.Bank.IBAN,
		BankSWIFT: p.Bank.SWIFT, WarnDays: p.Rules.WarnDays, BlockDays: p.Rules.BlockDays, SuspendDays: p.Rules.SuspendDays,
		Preview: treeProfilePreview(t, p)}
}

func (u *treeUI) profileRow(ctx context.Context, tenant string) (*TreeProfileRow, error) {
	p, err := u.b.Profile(ctx, tenant)
	if errors.Is(err, treebill.ErrNoProfile) {
		return treeProfileRow(tbTrans(ctx), tenant, nil), nil
	}
	if err != nil {
		return nil, err
	}
	return treeProfileRow(tbTrans(ctx), tenant, p), nil
}

func (u *treeUI) profile() *filament.BaseResource[*TreeProfileRow] {
	res := filament.NewResource[*TreeProfileRow]("tree-profile").
		ModelName("Billing profile").PluralModelName("Billing profile").
		NavigationGroup(u.o.NavigationGroup).NavigationIcon("heroicon-building-office").NavigationSort(40).
		RecordID(func(r *TreeProfileRow) string { return r.ID }).
		CanViewAny(u.canEditProfile).
		CanView(func(c *filament.Context, _ *TreeProfileRow) bool { return u.canEditProfile(c) }).
		CanEdit(func(c *filament.Context, _ *TreeProfileRow) bool { return u.canEditProfile(c) }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *TreeProfileRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*TreeProfileRow]) *tables.Table[*TreeProfileRow] {
		return t.Columns(
			tables.TextColumn[*TreeProfileRow]("name").Label("Billing name").Weight("bold"),
			tables.TextColumn[*TreeProfileRow]("currency").Label("Currency"),
			tables.TextColumn[*TreeProfileRow]("time_zone").Label("Time zone"),
			tables.TextColumn[*TreeProfileRow]("vat_rate_pct").Label("VAT %"),
		).Actions(tables.ViewAction[*TreeProfileRow](), tables.EditAction[*TreeProfileRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Who invoices are from").Description("The accounts you bill see this on every invoice.").Columns(2).Schema(
				forms.TextInput("name").Label("Billing name"),
				forms.TextInput("country").Label("Country"),
				forms.Textarea("address").Label("Address"),
				forms.TextInput("vat_number").Label("VAT number"),
				help(forms.Textarea("preview").Label("Invoices show").Disabled(), "Updates when you save."),
			),
			forms.Section("Invoicing").Columns(2).Schema(
				forms.TextInput("currency").Label("Currency").Required().HelperText("A three-letter code, e.g. SAR. It cannot change while you have active agreements."),
				forms.TextInput("time_zone").Label("Time zone").Required().HelperText("e.g. Asia/Riyadh. Invoice days and usage days follow it."),
				forms.TextInput("vat_rate_pct").Label("VAT %").HelperText("e.g. 15"),
				forms.TextInput("invoice_prefix").Label("Invoice number prefix"),
				forms.TextInput("payment_terms_days").Label("Days to pay").Numeric().HelperText("Blank: 14."),
			),
			forms.Section("Bank account").Description("Where the accounts you bill send their transfers.").Columns(2).Schema(
				forms.TextInput("bank_name").Label("Bank"),
				forms.TextInput("bank_account_name").Label("Account name"),
				forms.TextInput("bank_iban").Label("IBAN"),
				forms.TextInput("bank_swift").Label("SWIFT"),
			),
			forms.Section("Late payments").Description("Days after an invoice's due date.").Columns(3).Schema(
				forms.TextInput("warn_days").Label("Warn after").Numeric(),
				forms.TextInput("block_days").Label("Block after").Numeric(),
				forms.TextInput("suspend_days").Label("Suspend after").Numeric(),
			),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Billing profile").Columns(3).Schema(
			infolists.TextEntry("name").Label("Billing name").Weight("bold"),
			infolists.TextEntry("currency").Label("Currency"),
			infolists.TextEntry("time_zone").Label("Time zone"),
			infolists.TextEntry("preview").Label("Invoices show"),
		))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*TreeProfileRow, int, error) {
		t, ok := u.tenant(ctx)
		if !ok || !u.canEditProfile(ctx) {
			return nil, 0, nil
		}
		row, err := u.profileRow(ctx.GoContext(), t)
		if err != nil {
			return nil, 0, err
		}
		return []*TreeProfileRow{row}, 1, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*TreeProfileRow, error) {
		t, ok := u.tenant(ctx)
		if !ok || !u.canEditProfile(ctx) || id != t {
			return nil, errTreeNotFound
		}
		return u.profileRow(ctx.GoContext(), t)
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		t, ok := u.tenant(ctx)
		if !ok || !u.canEditProfile(ctx) || id != t {
			return errTreeNotFound
		}
		c := ctx.GoContext()
		p, err := u.b.Profile(c, t)
		switch {
		case errors.Is(err, treebill.ErrNoProfile):
			p = &treebill.Profile{TenantID: t, TimeZone: "UTC"}
		case err != nil:
			return err
		}
		set := func(key string, dst *string) {
			if v, ok := data[key]; ok {
				*dst = str(v)
			}
		}
		set("name", &p.Name)
		set("address", &p.Address)
		set("country", &p.Country)
		set("currency", &p.Currency)
		set("vat_number", &p.VATNumber)
		set("time_zone", &p.TimeZone)
		set("invoice_prefix", &p.InvoicePrefix)
		set("bank_name", &p.Bank.Bank)
		set("bank_account_name", &p.Bank.AccountName)
		set("bank_iban", &p.Bank.IBAN)
		set("bank_swift", &p.Bank.SWIFT)
		p.Currency = strings.ToUpper(p.Currency)
		if v, ok := data["vat_rate_pct"]; ok {
			if p.VATRate, err = bp(v); err != nil {
				return tbField("vat_rate_pct", err.Error())
			}
		}
		for key, dst := range map[string]*int{"payment_terms_days": &p.PaymentTermsDays, "warn_days": &p.Rules.WarnDays,
			"block_days": &p.Rules.BlockDays, "suspend_days": &p.Rules.SuspendDays} {
			if v, ok := data[key]; ok {
				if *dst, err = tbInt(key, v); err != nil {
					return err
				}
			}
		}
		p.TenantID = t
		if _, err := u.b.SaveProfile(c, *p); err != nil {
			field := "currency"
			if strings.Contains(err.Error(), "zone") {
				field = "time_zone"
			} else if strings.Contains(err.Error(), "rules") {
				field = "warn_days"
			} else if strings.Contains(err.Error(), "VAT") {
				field = "vat_rate_pct"
			}
			return tbErr(field, err)
		}
		return nil
	})
	return res
}

// ---- agreements --------------------------------------------------------------------------

// TreeAgreementRow is an agreement as the issuer or the payer sees it.
type TreeAgreementRow struct {
	ID           string `json:"id"`
	Role         string `json:"role"` // "Issuer": the tenant bills; "Payer": the tenant pays
	Counterparty string `json:"counterparty"`
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Terms        string `json:"terms"`
	Status       string `json:"status"`
	Start        string `json:"start"`
	End          string `json:"end"`
	Units        int    `json:"units"`
	PendingUnits int    `json:"pending_units"`
	canAct       bool
}

var treeKindLabels = map[string]string{"unit_days": "Per unit-day", "unit_block": "Block of units", "fixed": "Fixed fee"}

// treeTerms says an agreement's terms in one sentence, each part a whole
// translatable format.
func treeTerms(t func(string) string, a *treebill.Agreement) string {
	m := func(n int64) string { return tbMoneyText(n, a.Currency) }
	interval := func() string {
		switch a.Interval {
		case treebill.IntervalMonthly:
			return t("monthly")
		case treebill.IntervalYearly:
			return t("yearly")
		}
		return string(a.Interval)
	}
	switch a.Kind {
	case treebill.KindUnitDays:
		return fmt.Sprintf(t("%s per unit-day"), m(a.DailyRate))
	case treebill.KindUnitBlock:
		s := fmt.Sprintf(t("%d units at %s per unit, %s"), a.Units, m(a.UnitPrice), interval())
		if a.PendingUnits > 0 {
			s += fmt.Sprintf(t("; %d from the next period"), a.PendingUnits)
		}
		if a.Overage == treebill.OverageBill {
			return s + fmt.Sprintf(t("; extra units %s per unit-day"), m(a.DailyRate))
		}
		return s + t("; no extra units")
	case treebill.KindFixed:
		return fmt.Sprintf(t("%s, %s"), m(a.Amount), interval())
	}
	return ""
}

func (u *treeUI) agreementRow(t func(string) string, name func(string) string, tenant string, issuerCan bool, a *treebill.Agreement) *TreeAgreementRow {
	r := &TreeAgreementRow{ID: a.ID, Name: a.Name, Kind: string(a.Kind), Terms: treeTerms(t, a), Status: a.Status, Start: a.Start.String(),
		Units: a.Units, PendingUnits: a.PendingUnits}
	if a.End != nil {
		r.End = a.End.String()
	}
	if a.IssuerID == tenant {
		r.Role, r.Counterparty, r.canAct = "Issuer", name(a.PayerID), issuerCan && a.Status == treebill.StatusActive
	} else {
		r.Role, r.Counterparty = "Payer", name(a.IssuerID)
	}
	return r
}

// mine loads an agreement the tenant is a party to, or errTreeNotFound.
func (u *treeUI) mineAgreement(ctx context.Context, tenant, id string) (*treebill.Agreement, error) {
	a, err := u.b.Agreement(ctx, id)
	if err != nil {
		return nil, tbErr("", err)
	}
	if a.IssuerID != tenant && a.PayerID != tenant {
		return nil, errTreeNotFound
	}
	return a, nil
}

// issuerAgreement is mineAgreement for a row action: the tenant must be the
// issuer, and CanIssue.
func (u *treeUI) issuerAgreement(ctx context.Context, id string) (*treebill.Agreement, string, error) {
	c := filament.FromContext(ctx)
	t, ok := u.tenant(c)
	if !ok || !u.canIssue(c) {
		return nil, "", errors.New("you cannot change agreements")
	}
	a, err := u.b.Agreement(ctx, id)
	if err != nil {
		return nil, "", tbErr("", err)
	}
	if a.IssuerID != t {
		return nil, "", errTreeNotFound
	}
	return a, t, nil
}

func (u *treeUI) agreements() *filament.BaseResource[*TreeAgreementRow] {
	res := filament.NewResource[*TreeAgreementRow]("tree-agreements").
		ModelName("Agreement").PluralModelName("Agreements").
		NavigationGroup(u.o.NavigationGroup).NavigationIcon("heroicon-document-text").NavigationSort(41).
		RecordID(func(r *TreeAgreementRow) string { return r.ID }).
		CanViewAny(u.hasTenant).
		CanCreate(u.canIssue).
		CanEdit(func(*filament.Context, *TreeAgreementRow) bool { return false }).
		CanDelete(func(*filament.Context, *TreeAgreementRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	roles := map[string]string{"issuer": "Agreements I bill", "payer": "Agreements I pay"}
	res.Table(func(t *tables.Table[*TreeAgreementRow]) *tables.Table[*TreeAgreementRow] {
		return t.Columns(
			tables.BadgeColumn[*TreeAgreementRow]("role").Label("My role").Colors(map[string]string{"Issuer": "primary", "Payer": "gray"}),
			tables.TextColumn[*TreeAgreementRow]("name").Label("Agreement").Weight("bold").Searchable(),
			tables.TextColumn[*TreeAgreementRow]("counterparty").Label("Account"),
			tables.TextColumn[*TreeAgreementRow]("terms").Label("Terms"),
			tables.BadgeColumn[*TreeAgreementRow]("status").Label("Status").
				Colors(map[string]string{"active": "success", "ended": "gray"}).Labels(map[string]string{"active": "Active", "ended": "Ended"}),
			tables.TextColumn[*TreeAgreementRow]("start").Label("Starts"),
			tables.TextColumn[*TreeAgreementRow]("end").Label("Ends"),
		).Filters(
			tables.SelectFilter("role").Label("My role").Options(roles),
			tables.SelectFilter("status").Label("Status").Options(map[string]string{"active": "Active", "ended": "Ended"}),
		).Actions(
			tables.ViewAction[*TreeAgreementRow](),
			tables.Action[*TreeAgreementRow]("change_units").Label("Change units").Icon("heroicon-arrows-up-down").
				Visible(func(r *TreeAgreementRow) bool { return r.canAct && r.Kind == string(treebill.KindUnitBlock) }).
				Authorize(func(ctx context.Context, r *TreeAgreementRow) bool {
					_, _, err := u.issuerAgreement(ctx, r.ID)
					return err == nil
				}).
				ModalHeading("Change the units").
				ModalDescription("More units apply now and are charged for the rest of the period; fewer apply from the next period.").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.TextInput("units").Label("Units").Numeric().Required())
				}).
				Handle(func(ctx context.Context, r *TreeAgreementRow, data map[string]any) error {
					a, _, err := u.issuerAgreement(ctx, r.ID)
					if err != nil {
						return err
					}
					n, err := tbInt("units", data["units"])
					if err != nil {
						return err
					}
					_, err = u.b.ChangeUnits(ctx, a.ID, n, actor(ctx))
					return tbErr("units", err)
				}).SuccessMessage("Units changed"),
			tables.Action[*TreeAgreementRow]("end").Label("End").Icon("heroicon-no-symbol").Color("danger").
				Visible(func(r *TreeAgreementRow) bool { return r.canAct }).
				Authorize(func(ctx context.Context, r *TreeAgreementRow) bool {
					_, _, err := u.issuerAgreement(ctx, r.ID)
					return err == nil
				}).
				ModalHeading("End this agreement").
				ModalDescription("Billing stops on the date you choose. Blank: today.").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(forms.DatePicker("end").Label("Ends on"))
				}).
				Handle(func(ctx context.Context, r *TreeAgreementRow, data map[string]any) error {
					a, tenant, err := u.issuerAgreement(ctx, r.ID)
					if err != nil {
						return err
					}
					at, err := tbDate("end", data["end"])
					if err != nil {
						return err
					}
					if at.IsZero() {
						loc, err := u.b.ZoneFor(ctx, tenant)
						if err != nil {
							return err
						}
						at = u.b.Today(loc)
					}
					_, err = u.b.EndAgreement(ctx, a.ID, at, actor(ctx))
					return tbErr("end", err)
				}).SuccessMessage("Agreement ended"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Agreement").Description("How you bill one of the accounts directly below you.").Columns(2).Schema(
				forms.Select("payer_id").Label("Account").Required().OptionsUsing(func(ctx context.Context) []forms.Option { return u.childOptions(ctx) }),
				forms.TextInput("name").Label("Name").Required(),
				help(forms.Select("kind").Label("Billing").Required().Options(treeKindLabels),
					"Per unit-day bills what is used each day; a block bills a number of units in advance; a fixed fee bills one amount in advance."),
				help(forms.DatePicker("start").Label("Starts"), "Blank: today. No earlier than the first day of this month."),
				help(forms.DatePicker("end").Label("Ends"), "Blank: runs until you end it."),
			),
			forms.Section("Prices").Description("Amounts in your billing currency, e.g. 150.00.").Columns(2).Schema(
				forms.TextInput("daily_rate").Label("Price per unit-day").HelperText("Per unit-day billing, and extra units of a block."),
				forms.TextInput("units").Label("Units in the block").Numeric(),
				forms.TextInput("unit_price").Label("Price per unit").HelperText("Per interval."),
				forms.TextInput("amount").Label("Fixed fee").HelperText("Per interval."),
				forms.Select("interval").Label("Renews").Options(map[string]string{"monthly": "Monthly", "yearly": "Yearly"}).Default("monthly"),
				forms.Select("overage").Label("Extra units").Options(map[string]string{"bill": "Bill them per unit-day", "block": "Do not allow them"}).Default("bill"),
			),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Agreement").Columns(3).Schema(
			infolists.TextEntry("name").Label("Agreement").Weight("bold"),
			infolists.TextEntry("role").Label("My role"),
			infolists.TextEntry("counterparty").Label("Account"),
			infolists.TextEntry("terms").Label("Terms"),
			infolists.TextEntry("status").Label("Status"),
			infolists.TextEntry("start").Label("Starts"),
			infolists.TextEntry("end").Label("Ends"),
		))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, filters map[string]string) ([]*TreeAgreementRow, int, error) {
		t, ok := u.tenant(ctx)
		if !ok {
			return nil, 0, nil
		}
		c := ctx.GoContext()
		name := u.namer(c)
		issue := u.canIssue(ctx)
		var rows []*TreeAgreementRow
		if filters["role"] != "payer" {
			ags, _, err := u.b.Agreements(c, treebill.AgreementQuery{IssuerID: t, Status: filters["status"]})
			if err != nil {
				return nil, 0, err
			}
			for _, a := range ags {
				rows = append(rows, u.agreementRow(tbTransC(ctx), name, t, issue, a))
			}
		}
		if filters["role"] != "issuer" {
			ags, _, err := u.b.Agreements(c, treebill.AgreementQuery{PayerID: t, Status: filters["status"]})
			if err != nil {
				return nil, 0, err
			}
			for _, a := range ags {
				rows = append(rows, u.agreementRow(tbTransC(ctx), name, t, issue, a))
			}
		}
		return treePage(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*TreeAgreementRow, error) {
		t, ok := u.tenant(ctx)
		if !ok {
			return nil, errTreeNotFound
		}
		a, err := u.mineAgreement(ctx.GoContext(), t, id)
		if err != nil {
			return nil, err
		}
		return u.agreementRow(tbTransC(ctx), u.namer(ctx.GoContext()), t, u.canIssue(ctx), a), nil
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		t, ok := u.tenant(ctx)
		if !ok || !u.canIssue(ctx) {
			return errors.New("you cannot create agreements")
		}
		c := ctx.GoContext()
		payer := str(data["payer_id"])
		if child, err := u.isChild(c, t, payer); err != nil {
			return err
		} else if !child {
			return tbField("payer_id", "choose one of the accounts directly below you")
		}
		prof, err := u.b.Profile(c, t)
		if err != nil {
			return tbErr("payer_id", err)
		}
		a := treebill.Agreement{IssuerID: t, PayerID: payer, Name: str(data["name"]), Kind: treebill.Kind(str(data["kind"]))}
		if a.Name == "" {
			return tbField("name", "enter a name")
		}
		if a.DailyRate, err = tbMoney("daily_rate", data["daily_rate"], prof.Currency); err != nil {
			return err
		}
		if a.UnitPrice, err = tbMoney("unit_price", data["unit_price"], prof.Currency); err != nil {
			return err
		}
		if a.Amount, err = tbMoney("amount", data["amount"], prof.Currency); err != nil {
			return err
		}
		if a.Units, err = tbInt("units", data["units"]); err != nil {
			return err
		}
		if a.Kind != treebill.KindUnitDays {
			a.Interval = treebill.Interval(str(data["interval"]))
			if a.Interval == "" {
				a.Interval = treebill.IntervalMonthly
			}
		}
		if a.Kind == treebill.KindUnitBlock {
			a.Overage = treebill.Overage(str(data["overage"]))
			if a.Overage == "" {
				a.Overage = treebill.OverageBill
			}
		}
		if a.Start, err = tbDate("start", data["start"]); err != nil {
			return err
		}
		if end, err := tbDate("end", data["end"]); err != nil {
			return err
		} else if !end.IsZero() {
			a.End = &end
		}
		_, err = u.b.CreateAgreement(c, a)
		return tbErr("kind", err)
	})
	return res
}

// treePage cuts a page out of rows; perPage <= 0 is all of them.
func treePage[T any](rows []T, page, perPage int) []T {
	if perPage <= 0 {
		return rows
	}
	if page < 1 {
		page = 1
	}
	from := (page - 1) * perPage
	if from >= len(rows) {
		return nil
	}
	return rows[from:min(from+perPage, len(rows))]
}

// ---- charges -----------------------------------------------------------------------------

// TreeChargeRow is a one-off charge.
type TreeChargeRow struct {
	ID          string `json:"id"`
	Payer       string `json:"payer"`
	Description string `json:"description"`
	AmountText  string `json:"amount_text"`
	Ref         string `json:"ref"`
	State       string `json:"state"`
	Created     string `json:"created"`
}

func (u *treeUI) charges() *filament.BaseResource[*TreeChargeRow] {
	res := filament.NewResource[*TreeChargeRow]("tree-charges").
		ModelName("Charge").PluralModelName("Charges").
		NavigationGroup(u.o.NavigationGroup).NavigationIcon("heroicon-banknotes").NavigationSort(42).
		RecordID(func(r *TreeChargeRow) string { return r.ID }).
		CanViewAny(u.canIssue).
		CanView(func(c *filament.Context, _ *TreeChargeRow) bool { return u.canIssue(c) }).
		CanCreate(u.canIssue).
		CanEdit(func(*filament.Context, *TreeChargeRow) bool { return false }).
		CanDelete(func(*filament.Context, *TreeChargeRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*TreeChargeRow]) *tables.Table[*TreeChargeRow] {
		return t.Columns(
			tables.TextColumn[*TreeChargeRow]("description").Label("Description").Weight("bold"),
			tables.TextColumn[*TreeChargeRow]("payer").Label("Account"),
			tables.TextColumn[*TreeChargeRow]("amount_text").Label("Amount"),
			tables.BadgeColumn[*TreeChargeRow]("state").Label("Status").
				Colors(map[string]string{"Invoiced": "success", "Waiting for the next invoice": "warning"}),
			tables.TextColumn[*TreeChargeRow]("created").Label("Added"),
		).Actions(tables.ViewAction[*TreeChargeRow]())
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("One-off charge").Description("Added to the account's next monthly invoice.").Columns(2).Schema(
			forms.Select("payer_id").Label("Account").Required().OptionsUsing(func(ctx context.Context) []forms.Option { return u.childOptions(ctx) }),
			forms.TextInput("description").Label("Description").Required(),
			forms.TextInput("amount").Label("Amount").Required().HelperText("In your billing currency, e.g. 150.00."),
			forms.TextInput("ref").Label("Reference").HelperText("Optional. Sending the same reference twice adds the charge once."),
		))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Charge").Columns(3).Schema(
			infolists.TextEntry("description").Label("Description").Weight("bold"),
			infolists.TextEntry("payer").Label("Account"),
			infolists.TextEntry("amount_text").Label("Amount"),
			infolists.TextEntry("ref").Label("Reference"),
			infolists.TextEntry("state").Label("Status"),
			infolists.TextEntry("created").Label("Added"),
		))
	})
	row := func(name func(string) string, c *treebill.Charge) *TreeChargeRow {
		state := "Waiting for the next invoice"
		if c.InvoiceID != "" {
			state = "Invoiced"
		}
		return &TreeChargeRow{ID: c.ID, Payer: name(c.PayerID), Description: c.Description, AmountText: tbMoneyText(c.Amount, c.Currency),
			Ref: c.Ref, State: state, Created: c.CreatedAt.Format(timeLayout)}
	}
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*TreeChargeRow, int, error) {
		t, ok := u.tenant(ctx)
		if !ok || !u.canIssue(ctx) {
			return nil, 0, nil
		}
		q := treebill.ChargeQuery{IssuerID: t, Limit: perPage}
		if perPage > 0 && page > 1 {
			q.Offset = (page - 1) * perPage
		}
		cs, n, err := u.b.Charges(ctx.GoContext(), q)
		if err != nil {
			return nil, 0, err
		}
		name := u.namer(ctx.GoContext())
		rows := make([]*TreeChargeRow, 0, len(cs))
		for _, c := range cs {
			rows = append(rows, row(name, c))
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*TreeChargeRow, error) {
		t, ok := u.tenant(ctx)
		if !ok || !u.canIssue(ctx) {
			return nil, errTreeNotFound
		}
		cs, _, err := u.b.Charges(ctx.GoContext(), treebill.ChargeQuery{IssuerID: t})
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			if c.ID == id {
				return row(u.namer(ctx.GoContext()), c), nil
			}
		}
		return nil, errTreeNotFound
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		t, ok := u.tenant(ctx)
		if !ok || !u.canIssue(ctx) {
			return errors.New("you cannot add charges")
		}
		c := ctx.GoContext()
		payer := str(data["payer_id"])
		if child, err := u.isChild(c, t, payer); err != nil {
			return err
		} else if !child {
			return tbField("payer_id", "choose one of the accounts directly below you")
		}
		prof, err := u.b.Profile(c, t)
		if err != nil {
			return tbErr("payer_id", err)
		}
		amount, err := tbMoney("amount", data["amount"], prof.Currency)
		if err != nil {
			return err
		}
		ref := str(data["ref"])
		if ref == "" {
			ref = invoice.NewID("ref")
		}
		_, err = u.b.AddCharge(c, treebill.Charge{IssuerID: t, PayerID: payer, Description: str(data["description"]), Amount: amount, Ref: ref})
		return tbErr("amount", err)
	})
	return res
}

// ---- invoices ----------------------------------------------------------------------------

// TreeInvoiceRow is an invoice the tenant issued.
type TreeInvoiceRow struct {
	ID          string `json:"id"`
	Number      string `json:"number"`
	Payer       string `json:"payer"`
	TotalText   string `json:"total_text"`
	DueText     string `json:"due_text"`
	Status      string `json:"status"`
	Due         string `json:"due"`
	DaysOverdue int    `json:"days_overdue"`
	ProofBadge  string `json:"proof_badge"`
	PDFLink     string `json:"pdf_link"`
	ProofLink   string `json:"proof_link"`
	pending     int
	amountDue   int64
	currency    string
	canAct      bool
}

// zones returns the time zone of an issuer (Billing.ZoneFor, else UTC),
// remembered for the one request.
func (u *treeUI) zones(ctx context.Context) func(issuer string) *time.Location {
	seen := map[string]*time.Location{}
	return func(issuer string) *time.Location {
		if loc, ok := seen[issuer]; ok {
			return loc
		}
		loc, err := u.b.ZoneFor(ctx, issuer)
		if err != nil || loc == nil {
			loc = time.UTC
		}
		seen[issuer] = loc
		return loc
	}
}

// overdue is the days inv is past its due date, today and the due date both
// taken in the zone of the invoice's issuer, as standing counts them.
func (u *treeUI) overdue(inv *invoice.Invoice, zone func(string) *time.Location) int {
	if inv.Status != invoice.Open || inv.DueAt.IsZero() {
		return 0
	}
	loc := zone(strings.TrimPrefix(inv.IssuerID, "iss_tree_"))
	return max(u.b.Today(loc).Sub(treebill.DateOf(inv.DueAt.In(loc))), 0)
}

func (u *treeUI) issuedRow(name func(string) string, inv *invoice.Invoice, pending []*treebill.Proof, canAct bool, zone func(string) *time.Location) *TreeInvoiceRow {
	r := &TreeInvoiceRow{ID: inv.ID, Number: inv.Number, Payer: name(inv.Customer.ID), TotalText: tbMoneyText(inv.Total, inv.Currency),
		DueText: tbMoneyText(inv.AmountDue, inv.Currency), Status: string(inv.Status), DaysOverdue: u.overdue(inv, zone), pending: len(pending),
		amountDue: inv.AmountDue, currency: inv.Currency, canAct: canAct && inv.Status == invoice.Open,
		PDFLink: TreeBillingLink(u.o, "invoice", inv.ID)}
	if !inv.DueAt.IsZero() {
		r.Due = inv.DueAt.Format(timeLayout)
	}
	if len(pending) > 0 {
		r.ProofBadge = "Proof to review"
		r.ProofLink = TreeBillingLink(u.o, "proof", pending[0].ID)
	}
	return r
}

// pendingByInvoice groups an issuer's pending proofs by invoice, oldest first.
func (u *treeUI) pendingByInvoice(ctx context.Context, q treebill.ProofQuery) (map[string][]*treebill.Proof, error) {
	q.Status = treebill.ProofPending
	ps, _, err := u.b.Proofs(ctx, q)
	if err != nil {
		return nil, err
	}
	out := map[string][]*treebill.Proof{}
	for i := len(ps) - 1; i >= 0; i-- { // newest first from the store
		out[ps[i].InvoiceID] = append(out[ps[i].InvoiceID], ps[i])
	}
	return out, nil
}

// ownIssued loads an invoice the tenant issued (and may manage as issuer), or errTreeNotFound.
func (u *treeUI) ownIssued(ctx context.Context, id string) (*invoice.Invoice, string, error) {
	c := filament.FromContext(ctx)
	t, ok := u.tenant(c)
	if !ok || !u.canIssue(c) {
		return nil, "", errors.New("you cannot manage these invoices")
	}
	inv, err := u.b.Invoice(ctx, id)
	if err != nil {
		return nil, "", tbErr("", err)
	}
	if strings.TrimPrefix(inv.IssuerID, "iss_tree_") != t {
		return nil, "", errTreeNotFound
	}
	return inv, t, nil
}

func (u *treeUI) issued() *filament.BaseResource[*TreeInvoiceRow] {
	res := filament.NewResource[*TreeInvoiceRow]("tree-issued").
		ModelName("Issued invoice").PluralModelName("Issued invoices").
		NavigationGroup(u.o.NavigationGroup).NavigationIcon("heroicon-document-arrow-up").NavigationSort(43).
		RecordID(func(r *TreeInvoiceRow) string { return r.ID }).
		CanViewAny(u.canIssue).
		CanView(func(c *filament.Context, _ *TreeInvoiceRow) bool { return u.canIssue(c) }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *TreeInvoiceRow) bool { return false }).
		CanDelete(func(*filament.Context, *TreeInvoiceRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	allowed := func(ctx context.Context, r *TreeInvoiceRow) bool {
		_, _, err := u.ownIssued(ctx, r.ID)
		return err == nil
	}
	res.Table(func(t *tables.Table[*TreeInvoiceRow]) *tables.Table[*TreeInvoiceRow] {
		return t.Columns(
			tables.TextColumn[*TreeInvoiceRow]("number").Label("Invoice").Weight("bold").Searchable(),
			tables.TextColumn[*TreeInvoiceRow]("payer").Label("Account"),
			tables.TextColumn[*TreeInvoiceRow]("total_text").Label("Total"),
			tables.BadgeColumn[*TreeInvoiceRow]("status").Label("Status").Colors(invoiceStatusColors).Labels(invoiceStatusLabels),
			tables.TextColumn[*TreeInvoiceRow]("due").Label("Due"),
			tables.TextColumn[*TreeInvoiceRow]("days_overdue").Label("Days overdue"),
			tables.BadgeColumn[*TreeInvoiceRow]("proof_badge").Label("Proof").Colors(map[string]string{"Proof to review": "warning"}),
		).Filters(
			tables.SelectFilter("status").Label("Status").Options(invoiceStatusLabels),
		).Actions(
			tables.ViewAction[*TreeInvoiceRow](),
			tables.Action[*TreeInvoiceRow]("pdf").Label("Download PDF").Icon("heroicon-document-arrow-down").
				Visible(func(r *TreeInvoiceRow) bool { return r.PDFLink != "" }).
				URL(func(r *TreeInvoiceRow) string { return r.PDFLink }),
			tables.Action[*TreeInvoiceRow]("view_proof").Label("View proof").Icon("heroicon-eye").
				Visible(func(r *TreeInvoiceRow) bool { return r.ProofLink != "" }).
				URL(func(r *TreeInvoiceRow) string { return r.ProofLink }),
			tables.Action[*TreeInvoiceRow]("review_proof").Label("Review proof").Icon("heroicon-clipboard-document-check").Color("primary").
				Visible(func(r *TreeInvoiceRow) bool { return r.canAct && r.pending > 0 }).Authorize(allowed).
				ModalHeading("Review the payment proof").
				ModalDescription("Accepting records the payment on the invoice. Rejecting tells the payer why.").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.Select("decision").Label("Decision").Required().Options(map[string]string{"accept": "Accept", "reject": "Reject"}),
						forms.TextInput("amount").Label("Amount received").HelperText("Blank: the amount on the proof. Used when accepting."),
						help(forms.Textarea("reason").Label("Reason"), "Required when rejecting; the payer sees it."),
					)
				}).
				Handle(func(ctx context.Context, r *TreeInvoiceRow, data map[string]any) error {
					inv, tenant, err := u.ownIssued(ctx, r.ID)
					if err != nil {
						return err
					}
					pend, err := u.pendingByInvoice(ctx, treebill.ProofQuery{InvoiceID: inv.ID, IssuerID: tenant})
					if err != nil {
						return err
					}
					ps := pend[inv.ID]
					if len(ps) == 0 || ps[0].IssuerID != tenant {
						return errors.New("there is no proof waiting for review")
					}
					switch str(data["decision"]) {
					case "accept":
						amount, err := tbMoney("amount", data["amount"], inv.Currency)
						if err != nil {
							return err
						}
						if err := tbOver(tbTrans(ctx), "amount", amount, inv.AmountDue, inv.Currency); err != nil {
							return err
						}
						_, err = u.b.AcceptProof(ctx, ps[0].ID, amount, actor(ctx))
						return tbErr("amount", err)
					case "reject":
						reason := str(data["reason"])
						if reason == "" {
							return tbField("reason", "say why the proof is rejected")
						}
						_, err = u.b.RejectProof(ctx, ps[0].ID, reason, actor(ctx))
						return tbErr("reason", err)
					}
					return tbField("decision", "choose accept or reject")
				}).SuccessMessage("Proof reviewed"),
			tables.Action[*TreeInvoiceRow]("record_payment").Label("Record payment").Icon("heroicon-check-circle").Color("success").
				Visible(func(r *TreeInvoiceRow) bool { return r.canAct }).Authorize(allowed).
				ModalHeading("Record a payment received outside the proofs").
				Form(func(f *forms.Form) *forms.Form {
					return f.Schema(
						forms.TextInput("reference").Label("Reference (bank transfer, cheque)").Required(),
						forms.TextInput("amount").Label("Amount").HelperText("Blank: the whole amount due."),
					)
				}).
				Handle(func(ctx context.Context, r *TreeInvoiceRow, data map[string]any) error {
					inv, tenant, err := u.ownIssued(ctx, r.ID)
					if err != nil {
						return err
					}
					if str(data["reference"]) == "" {
						return tbField("reference", "enter a reference")
					}
					amount, err := tbMoney("amount", data["amount"], inv.Currency)
					if err != nil {
						return err
					}
					if err := tbOver(tbTrans(ctx), "amount", amount, inv.AmountDue, inv.Currency); err != nil {
						return err
					}
					_, err = u.b.RecordPayment(ctx, inv.ID, tenant, amount, str(data["reference"]), actor(ctx))
					return tbErr("amount", err)
				}).SuccessMessage("Payment recorded"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Invoice").Schema(forms.TextInput("number").Label("Invoice").Disabled()))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Invoice").Columns(3).Schema(
			infolists.TextEntry("number").Label("Invoice").Weight("bold"),
			infolists.BadgeEntry("status").Colors(invoiceStatusColors),
			infolists.TextEntry("payer").Label("Account"),
			infolists.TextEntry("total_text").Label("Total").Weight("bold"),
			infolists.TextEntry("due_text").Label("Amount due"),
			infolists.TextEntry("due").Label("Due"),
			infolists.TextEntry("days_overdue").Label("Days overdue"),
			infolists.TextEntry("proof_badge").Label("Proof"),
		))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, filters map[string]string) ([]*TreeInvoiceRow, int, error) {
		t, ok := u.tenant(ctx)
		if !ok || !u.canIssue(ctx) {
			return nil, 0, nil
		}
		c := ctx.GoContext()
		q := treebill.InvoiceQuery{IssuerID: t, Status: invoice.Status(filters["status"]), Limit: perPage}
		if perPage > 0 && page > 1 {
			q.Offset = (page - 1) * perPage
		}
		list, n, err := u.b.Invoices(c, q)
		if err != nil {
			return nil, 0, err
		}
		pend, err := u.pendingByInvoice(c, treebill.ProofQuery{IssuerID: t})
		if err != nil {
			return nil, 0, err
		}
		name, zone := u.namer(c), u.zones(c)
		rows := make([]*TreeInvoiceRow, 0, len(list))
		for _, inv := range list {
			if inv.Status != invoice.Draft {
				rows = append(rows, u.issuedRow(name, inv, pend[inv.ID], true, zone))
			}
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*TreeInvoiceRow, error) {
		c := ctx.GoContext()
		inv, t, err := u.ownIssued(c, id)
		if err != nil {
			return nil, errTreeNotFound
		}
		pend, err := u.pendingByInvoice(c, treebill.ProofQuery{InvoiceID: id, IssuerID: t})
		if err != nil {
			return nil, err
		}
		return u.issuedRow(u.namer(c), inv, pend[id], true, u.zones(c)), nil
	})
	return res
}

// ---- bills -------------------------------------------------------------------------------

// TreeBillRow is an invoice the tenant pays.
type TreeBillRow struct {
	ID          string `json:"id"`
	Number      string `json:"number"`
	Issuer      string `json:"issuer"`
	TotalText   string `json:"total_text"`
	DueText     string `json:"due_text"`
	Status      string `json:"status"`
	Due         string `json:"due"`
	DaysOverdue int    `json:"days_overdue"`
	Proofs      string `json:"proofs"`
	PDFLink     string `json:"pdf_link"`
	// the upload form's fields
	InvoiceID string `json:"invoice_id,omitempty"`
	ProofFile string `json:"proof_file,omitempty"`
	Amount    string `json:"amount,omitempty"`
	Reference string `json:"reference,omitempty"`
}

var treeProofLabels = map[string]string{treebill.ProofPending: "Waiting for review", treebill.ProofAccepted: "Accepted", treebill.ProofRejected: "Rejected"}

func (u *treeUI) billRow(tr func(string) string, name func(string) string, inv *invoice.Invoice, proofs []*treebill.Proof, zone func(string) *time.Location) *TreeBillRow {
	r := &TreeBillRow{ID: inv.ID, Number: inv.Number, Issuer: name(strings.TrimPrefix(inv.IssuerID, "iss_tree_")),
		TotalText: tbMoneyText(inv.Total, inv.Currency), DueText: tbMoneyText(inv.AmountDue, inv.Currency), Status: string(inv.Status),
		DaysOverdue: u.overdue(inv, zone), PDFLink: TreeBillingLink(u.o, "invoice", inv.ID)}
	if !inv.DueAt.IsZero() {
		r.Due = inv.DueAt.Format(timeLayout)
	}
	var parts []string
	for i := len(proofs) - 1; i >= 0; i-- {
		p := proofs[i]
		s := fmt.Sprintf(tr("%s: %s"), tbMoneyText(p.Amount, inv.Currency), tr(treeProofLabels[p.Status]))
		if p.Status == treebill.ProofRejected && p.Reason != "" {
			s += " (" + p.Reason + ")"
		}
		parts = append(parts, s)
	}
	r.Proofs = strings.Join(parts, "\n")
	return r
}

func (u *treeUI) bills() *filament.BaseResource[*TreeBillRow] {
	res := filament.NewResource[*TreeBillRow]("tree-bills").
		ModelName("Proof of payment").PluralModelName("Bills").
		NavigationGroup(u.o.NavigationGroup).NavigationIcon("heroicon-receipt-percent").NavigationSort(44).
		RecordID(func(r *TreeBillRow) string { return r.ID }).
		CanViewAny(u.hasTenant).
		CanCreate(u.canPay).
		CanEdit(func(*filament.Context, *TreeBillRow) bool { return false }).
		CanDelete(func(*filament.Context, *TreeBillRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*TreeBillRow]) *tables.Table[*TreeBillRow] {
		return t.Columns(
			tables.TextColumn[*TreeBillRow]("number").Label("Invoice").Weight("bold").Searchable(),
			tables.TextColumn[*TreeBillRow]("issuer").Label("From"),
			tables.TextColumn[*TreeBillRow]("total_text").Label("Total"),
			tables.BadgeColumn[*TreeBillRow]("status").Label("Status").Colors(invoiceStatusColors).Labels(invoiceStatusLabels),
			tables.TextColumn[*TreeBillRow]("due").Label("Due"),
			tables.TextColumn[*TreeBillRow]("proofs").Label("Proofs of payment"),
		).Filters(
			tables.SelectFilter("status").Label("Status").Options(invoiceStatusLabels),
		).Actions(
			tables.ViewAction[*TreeBillRow](),
			tables.Action[*TreeBillRow]("pdf").Label("Download PDF").Icon("heroicon-document-arrow-down").
				Visible(func(r *TreeBillRow) bool { return r.PDFLink != "" }).
				URL(func(r *TreeBillRow) string { return r.PDFLink }),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Upload a proof of payment").
			Description("After you pay an invoice by bank transfer, upload the receipt. The invoice stays open until it is reviewed.").Columns(2).Schema(
			forms.Select("invoice_id").Label("Invoice").Required().OptionsUsing(func(ctx context.Context) []forms.Option { return u.openBillOptions(ctx) }),
			forms.TextInput("amount").Label("Amount paid").HelperText("e.g. 150.00. Blank: everything that is due."),
			forms.FileUpload("proof_file").Label("Receipt").Required().Disk(u.b.Files()).Directory("tree-proof-uploads").PreserveFilenames().
				MaxSize(treebill.MaxProofSize/1024).AcceptedFileTypes("application/pdf", "image/png", "image/jpeg").
				HelperText("A PDF, PNG or JPEG of at most 10 MB."),
			forms.TextInput("reference").Label("Bank reference"),
		))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Bill").Columns(3).Schema(
			infolists.TextEntry("number").Label("Invoice").Weight("bold"),
			infolists.BadgeEntry("status").Colors(invoiceStatusColors),
			infolists.TextEntry("issuer").Label("From"),
			infolists.TextEntry("total_text").Label("Total").Weight("bold"),
			infolists.TextEntry("due_text").Label("Amount due"),
			infolists.TextEntry("due").Label("Due"),
			infolists.TextEntry("days_overdue").Label("Days overdue"),
			infolists.TextEntry("proofs").Label("Proofs of payment"),
		))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, filters map[string]string) ([]*TreeBillRow, int, error) {
		t, ok := u.tenant(ctx)
		if !ok {
			return nil, 0, nil
		}
		c := ctx.GoContext()
		// the invoice store also holds the payer's other invoices, so filter to treebill's here
		list, _, err := u.b.Invoices(c, treebill.InvoiceQuery{PayerID: t, Status: invoice.Status(filters["status"])})
		if err != nil {
			return nil, 0, err
		}
		var mine []*invoice.Invoice
		for _, inv := range list {
			if inv.Status != invoice.Draft && strings.HasPrefix(inv.IssuerID, "iss_tree_") && inv.Customer.ID == t {
				mine = append(mine, inv)
			}
		}
		n := len(mine)
		mine = treePage(mine, page, perPage)
		proofs, err := u.proofsByInvoice(c, treebill.ProofQuery{PayerID: t})
		if err != nil {
			return nil, 0, err
		}
		name, zone := u.namer(c), u.zones(c)
		rows := make([]*TreeBillRow, 0, len(mine))
		for _, inv := range mine {
			rows = append(rows, u.billRow(tbTransC(ctx), name, inv, proofs[inv.ID], zone))
		}
		return rows, n, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*TreeBillRow, error) {
		t, ok := u.tenant(ctx)
		if !ok {
			return nil, errTreeNotFound
		}
		c := ctx.GoContext()
		inv, err := u.b.Invoice(c, id)
		if err != nil || inv.Customer.ID != t || inv.Status == invoice.Draft {
			return nil, errTreeNotFound
		}
		proofs, err := u.proofsByInvoice(c, treebill.ProofQuery{InvoiceID: id, PayerID: t})
		if err != nil {
			return nil, err
		}
		return u.billRow(tbTrans(c), u.namer(c), inv, proofs[id], u.zones(c)), nil
	})
	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		t, ok := u.tenant(ctx)
		if !ok || !u.canPay(ctx) {
			return errors.New("you cannot upload proofs of payment")
		}
		c := ctx.GoContext()
		inv, err := u.b.Invoice(c, str(data["invoice_id"]))
		if err != nil || inv.Customer.ID != t {
			return tbField("invoice_id", "choose one of your open invoices")
		}
		amount, err := tbMoney("amount", data["amount"], inv.Currency)
		if err != nil {
			return err
		}
		if err := tbOver(tbTransC(ctx), "amount", amount, inv.AmountDue, inv.Currency); err != nil {
			return err
		}
		file := firstFile(data["proof_file"])
		disk := storage.Disk(u.b.Files())
		if file == "" || disk == nil {
			return tbField("proof_file", "attach the receipt")
		}
		rd, err := disk.GetStream(file)
		if err != nil {
			return tbField("proof_file", "attach the receipt")
		}
		defer rd.Close()
		_, err = u.b.SubmitProof(c, inv.ID, t, rd, path.Base(file), "", 0, amount, str(data["reference"]), actor(c))
		if err != nil {
			field := "proof_file"
			if strings.Contains(err.Error(), "proof is for") {
				field = "amount"
			} else if strings.Contains(err.Error(), "open invoice") {
				field = "invoice_id"
			}
			return tbErr(field, err)
		}
		_ = disk.Delete(file) // SubmitProof keeps its own copy
		return nil
	})
	return res
}

func (u *treeUI) proofsByInvoice(ctx context.Context, q treebill.ProofQuery) (map[string][]*treebill.Proof, error) {
	ps, _, err := u.b.Proofs(ctx, q)
	if err != nil {
		return nil, err
	}
	out := map[string][]*treebill.Proof{}
	for _, p := range ps {
		out[p.InvoiceID] = append(out[p.InvoiceID], p)
	}
	return out, nil
}

func (u *treeUI) openBillOptions(ctx context.Context) []forms.Option {
	c := filament.FromContext(ctx)
	t, ok := u.tenant(c)
	if !ok {
		return nil
	}
	list, _, err := u.b.Invoices(ctx, treebill.InvoiceQuery{PayerID: t, Status: invoice.Open})
	if err != nil {
		return nil
	}
	var out []forms.Option
	for _, inv := range list {
		if strings.HasPrefix(inv.IssuerID, "iss_tree_") && inv.Customer.ID == t {
			out = append(out, forms.Option{Value: inv.ID, Label: fmt.Sprintf(tbTrans(ctx)("%s · %s due"), inv.Number, tbMoneyText(inv.AmountDue, inv.Currency))})
		}
	}
	return out
}

// ---- usage -------------------------------------------------------------------------------

// TreeUsageRow is one day's unit-days.
type TreeUsageRow struct {
	ID    string `json:"id"`
	Date  string `json:"date"`
	Units int    `json:"units"`
}

const treeUsageDays = 60

// usageDays returns the last 60 days of unit-days of the tenant's subtree,
// oldest first, in the zone of the nearest billing profile.
func (u *treeUI) usageDays(ctx context.Context, tenant string) ([]*TreeUsageRow, error) {
	loc, err := u.b.ZoneFor(ctx, tenant)
	if err != nil {
		return nil, err
	}
	today := u.b.Today(loc)
	from := today.AddDays(-(treeUsageDays - 1))
	counts, err := u.b.DailyUnits(ctx, tenant, from, today.AddDays(1), loc)
	if err != nil {
		return nil, tbErr("", err)
	}
	rows := make([]*TreeUsageRow, 0, treeUsageDays)
	for i := 0; i < treeUsageDays && i < len(counts); i++ {
		d := from.AddDays(i).String()
		rows = append(rows, &TreeUsageRow{ID: d, Date: d, Units: counts[i]})
	}
	return rows, nil
}

func (u *treeUI) usage() *filament.BaseResource[*TreeUsageRow] {
	res := filament.NewResource[*TreeUsageRow]("tree-usage").
		ModelName("Usage").PluralModelName("Usage").
		NavigationGroup(u.o.NavigationGroup).NavigationIcon("heroicon-chart-bar").NavigationSort(45).
		RecordID(func(r *TreeUsageRow) string { return r.ID }).
		CanViewAny(u.hasTenant).
		CanView(func(c *filament.Context, _ *TreeUsageRow) bool { return u.hasTenant(c) }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *TreeUsageRow) bool { return false }).
		CanDelete(func(*filament.Context, *TreeUsageRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*TreeUsageRow]) *tables.Table[*TreeUsageRow] {
		return t.Columns(
			tables.TextColumn[*TreeUsageRow]("date").Label("Day").Weight("bold"),
			tables.TextColumn[*TreeUsageRow]("units").Label("Unit-days"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(forms.Section("Usage").Schema(forms.TextInput("date").Label("Day").Disabled()))
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(infolists.Section("Usage").Columns(2).Schema(
			infolists.TextEntry("date").Label("Day").Weight("bold"), infolists.TextEntry("units").Label("Unit-days")))
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*TreeUsageRow, int, error) {
		t, ok := u.tenant(ctx)
		if !ok {
			return nil, 0, nil
		}
		rows, err := u.usageDays(ctx.GoContext(), t)
		if err != nil {
			return nil, 0, err
		}
		for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 { // newest first
			rows[i], rows[j] = rows[j], rows[i]
		}
		return treePage(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*TreeUsageRow, error) {
		t, ok := u.tenant(ctx)
		if !ok {
			return nil, errTreeNotFound
		}
		rows, err := u.usageDays(ctx.GoContext(), t)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.ID == id {
				return r, nil
			}
		}
		return nil, errTreeNotFound
	})
	return res
}
