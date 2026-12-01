package panels

import (
	"context"
	"fmt"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
)

// WhiteLabelOptions configure WhiteLabel.
type WhiteLabelOptions struct {
	// Partners: the panel is a partner org's own panel (its tenant is the
	// partner), not the customers' panel.
	Partners bool
}

func filamentBrand(b *partners.Brand) *filament.Brand {
	return &filament.Brand{Name: b.Name, Tagline: b.Tagline, LogoURL: b.LogoURL, LogoDarkURL: b.LogoDarkURL, FaviconURL: b.FaviconURL,
		PrimaryColor: b.PrimaryColor, AccentColor: b.AccentColor, FontFamily: b.FontFamily, SupportEmail: b.SupportEmail,
		SupportPhone: b.SupportPhone, HidePoweredBy: b.HidePoweredBy}
}

// WhiteLabel brands a panel with partners' brands (gofilament's
// Panel.BrandUsing, used by the web pages and the Flutter client): on a
// partner's verified custom domain its brand, else the brand of the
// tenant's partner (the customers' panel) or of the partner org itself
// (partner panels, Options.Partners), else the panel's own.
func WhiteLabel(p *filament.Panel, m *partners.Manager, opts ...WhiteLabelOptions) {
	var o WhiteLabelOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	p.BrandUsing(func(ctx *filament.Context) *filament.Brand {
		c := ctx.GoContext()
		if ctx.Request != nil {
			if _, b := m.BrandForHost(c, ctx.Request.Host); b != nil {
				return filamentBrand(b)
			}
		}
		var b *partners.Brand
		if o.Partners {
			_, b = m.BrandForPartnerTenant(c, ctx.Tenant())
		} else {
			_, b = m.BrandForTenant(c, ctx.Tenant())
		}
		if b == nil {
			return nil
		}
		return filamentBrand(b)
	})
}

// BrandRow is a partner's brand settings as its panel shows them.
type BrandRow struct {
	ID string `json:"id"`
	partners.Brand
	State      string `json:"state"`
	DomainText string `json:"domain_text"`
	TXTName    string `json:"txt_name"`
}

func brandRow(ctx context.Context, m *partners.Manager, p *partners.Partner) *BrandRow {
	r := &BrandRow{ID: p.ID, State: "In use"}
	if p.Brand != nil {
		r.Brand = *p.Brand
	}
	if ok, why := m.WhiteLabelAllowed(ctx, p); !ok {
		r.State = "Not shown: " + why
	} else if r.Name == "" {
		r.State = "Not set: the platform's brand is shown"
	}
	switch {
	case r.Domain == "":
		r.DomainText = "No custom domain"
	case r.DomainVerifiedAt.IsZero():
		r.DomainText = "Waiting for the DNS record"
		r.TXTName = partners.DomainRecord(r.Domain)
	default:
		r.DomainText = "Verified " + day(r.DomainVerifiedAt)
	}
	return r
}

// myBrand is where a reseller or distributor sets its white-label brand.
func myBrand(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*BrandRow] {
	mine := func(ctx context.Context) (*partners.Partner, error) {
		fc := filament.FromContext(ctx)
		if fc == nil {
			return nil, errNoPartner
		}
		p, err := o.PartnerOf(fc)
		if err != nil {
			return nil, errNoPartner
		}
		return p, nil
	}
	res := filament.NewResource[*BrandRow]("partner-brand").
		ModelName("Brand").PluralModelName("Brand").
		NavigationGroup(group).NavigationIcon("heroicon-paint-brush").NavigationSort(10).
		RecordID(func(r *BrandRow) string { return r.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *BrandRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Table(func(t *tables.Table[*BrandRow]) *tables.Table[*BrandRow] {
		return t.Columns(
			tables.TextColumn[*BrandRow]("name").Label("Brand").Weight("bold"),
			tables.TextColumn[*BrandRow]("state").Label("State"),
			tables.TextColumn[*BrandRow]("domain").Label("Domain"),
			tables.TextColumn[*BrandRow]("domain_text").Label(""),
		).Actions(
			tables.ViewAction[*BrandRow](), tables.EditAction[*BrandRow](),
			tables.Action[*BrandRow]("verify").Label("Verify domain").Icon("heroicon-check-badge").
				Visible(func(r *BrandRow) bool { return r.Domain != "" && r.DomainVerifiedAt.IsZero() }).
				Handle(func(ctx context.Context, r *BrandRow, _ map[string]any) error {
					p, err := mine(ctx)
					if err != nil {
						return err
					}
					_, err = m.VerifyDomain(ctx, p.ID)
					return pErr(err)
				}).SuccessMessage("Domain verified"),
		)
	})
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Brand").Description("Your customers see it in their panel, on your domain, in emails and on your invoices.").
				Columns(2).Schema(
				forms.TextInput("name").Label("Brand name").Required(),
				forms.TextInput("tagline").Label("Tagline"),
				forms.TextInput("logo_url").Label("Logo address").HelperText("https://…, about 160×32"),
				forms.TextInput("logo_dark_url").Label("Logo for dark mode"),
				forms.TextInput("favicon_url").Label("Favicon address"),
				forms.TextInput("font_family").Label("Font").HelperText("A Google Font name, e.g. Inter"),
				forms.TextInput("primary_color").Label("Main colour").HelperText("e.g. #4F46E5"),
				forms.TextInput("accent_color").Label("Accent colour"),
				forms.Toggle("hide_powered_by").Label(`Hide "Powered by"`),
			),
			forms.Section("Contact and email").Columns(2).Schema(
				forms.TextInput("support_email").Label("Support email").Email(),
				forms.TextInput("support_phone").Label("Support phone"),
				forms.TextInput("email_from_name").Label("Emails come from (name)"),
				forms.TextInput("email_from_address").Label("Emails come from (address)").Email().
					HelperText("Ask us to allow sending from your domain first."),
			),
			forms.Section("Invoices and domain").Columns(2).Schema(
				help(forms.Textarea("invoice_footer").Label("Invoice footer"), "Bank details, legal text."),
				forms.TextInput("domain").Label("Custom domain").HelperText("e.g. portal.yourcompany.com, pointed at our servers (CNAME)."),
			),
		)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(
			infolists.Section("Brand").Columns(3).Schema(
				infolists.TextEntry("name").Label("Brand").Weight("bold"), infolists.TextEntry("state").Label("State"),
				infolists.TextEntry("primary_color").Label("Main colour"), infolists.TextEntry("logo_url").Label("Logo"),
				infolists.TextEntry("email_from_address").Label("Emails from"), infolists.TextEntry("support_email").Label("Support"),
			),
			infolists.Section("Custom domain: add this TXT record at your DNS provider, then Verify domain").Columns(3).Schema(
				infolists.TextEntry("domain").Label("Domain"), infolists.TextEntry("domain_text").Label("State"),
				infolists.TextEntry("txt_name").Label("TXT record name").Copyable(), infolists.TextEntry("domain_token").Label("TXT value").Copyable(),
			),
		)
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		p, err := o.PartnerOf(ctx)
		if err != nil || p.ID != id {
			return fmt.Errorf("record not found")
		}
		b := partners.Brand{}
		if p.Brand != nil {
			b = *p.Brand
		}
		for key, dst := range map[string]*string{"name": &b.Name, "tagline": &b.Tagline, "logo_url": &b.LogoURL, "logo_dark_url": &b.LogoDarkURL,
			"favicon_url": &b.FaviconURL, "font_family": &b.FontFamily, "primary_color": &b.PrimaryColor, "accent_color": &b.AccentColor,
			"support_email": &b.SupportEmail, "support_phone": &b.SupportPhone, "email_from_name": &b.EmailFromName,
			"email_from_address": &b.EmailFromAddress, "invoice_footer": &b.InvoiceFooter, "domain": &b.Domain} {
			if v, ok := data[key]; ok {
				*dst = str(v)
			}
		}
		if v, ok := data["hide_powered_by"]; ok {
			b.HidePoweredBy = truthy(v)
		}
		if _, err := m.SaveBrand(ctx.GoContext(), p.ID, b, actor(ctx.GoContext())); err != nil {
			return pFieldErr("name", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*BrandRow, int, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil {
			return nil, 0, nil
		}
		return []*BrandRow{brandRow(ctx.GoContext(), m, p)}, 1, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*BrandRow, error) {
		p, err := o.PartnerOf(ctx)
		if err != nil || p.ID != id {
			return nil, fmt.Errorf("record not found")
		}
		return brandRow(ctx.GoContext(), m, p), nil
	})
	return res
}

// brandActions block or allow a partner's brand (staff).
func brandActions(m *partners.Manager) []*tables.TableAction[*PartnerRow] {
	hasBrand := func(p *PartnerRow) bool { return p.Brand != nil && p.Brand.Name != "" }
	return []*tables.TableAction[*PartnerRow]{
		tables.Action[*PartnerRow]("block_brand").Label("Block brand").Icon("heroicon-no-symbol").Color("danger").
			Visible(func(p *PartnerRow) bool { return hasBrand(p) && !p.Brand.Blocked }).
			Form(func(f *forms.Form) *forms.Form { return f.Schema(forms.Textarea("reason").Label("Why").Required()) }).
			Handle(func(ctx context.Context, p *PartnerRow, data map[string]any) error {
				_, err := m.BlockBrand(ctx, p.ID, true, str(data["reason"]), actor(ctx))
				return pErr(err)
			}).SuccessMessage("Brand blocked: the platform's brand is shown"),
		tables.Action[*PartnerRow]("allow_brand").Label("Allow brand").Icon("heroicon-check").
			Visible(func(p *PartnerRow) bool { return p.Brand != nil && p.Brand.Blocked }).
			Handle(func(ctx context.Context, p *PartnerRow, _ map[string]any) error {
				_, err := m.BlockBrand(ctx, p.ID, false, "", actor(ctx))
				return pErr(err)
			}).SuccessMessage("Brand allowed"),
	}
}
