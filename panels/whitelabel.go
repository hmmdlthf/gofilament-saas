package panels

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/panelthemes"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/hmmdlthf/golaravel/pkg/customdomain"
)

// WhiteLabelOptions configure WhiteLabel.
type WhiteLabelOptions struct {
	// Partners: the panel is a partner org's own panel (its tenant is the
	// partner), not the customers' panel.
	Partners bool
	// Themes puts the theme somebody chose for the panel over the brand's
	// colours: the tenant's own choice, else its reseller's, else the
	// distributor's.
	Themes *panelthemes.Themes
	// OwnTheme says whether a tenant's own choice counts, e.g. by plan.
	// nil: always.
	OwnTheme func(ctx *filament.Context) bool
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
	brand := func(ctx *filament.Context) *filament.Brand {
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
	}
	p.BrandUsing(func(ctx *filament.Context) *filament.Brand {
		b := brand(ctx)
		if o.Themes == nil || ctx.Tenant() == "" {
			return b
		}
		c, resolve := ctx.GoContext(), o.Themes.Resolve
		if o.OwnTheme != nil && !o.OwnTheme(ctx) {
			resolve = o.Themes.ResolveAbove
		}
		look, err := resolve(c, ctx.Tenant(), m.AccountsAbove(c, ctx.Tenant())...)
		if err != nil || look.Theme.IsZero() {
			return b
		}
		if b == nil {
			b = &filament.Brand{}
		}
		themed := b.WithTheme(look.Theme)
		return &themed
	})
}

// BrandRow is a partner's brand settings as its panel shows them.
type BrandRow struct {
	ID string `json:"id"`
	partners.Brand
	PartnerName string `json:"partner_name,omitempty"`
	// DNSRecords are the records an unverified domain still needs, as text
	// for AI apps (people get the DomainSetup steps).
	DNSRecords string `json:"dns_records,omitempty"`
	State      string `json:"state"`
	DomainText string `json:"domain_text"`
	CNAME      string `json:"cname"`
	// the upload fields, filled with the stored paths
	LogoFile     string `json:"logo_file,omitempty"`
	LogoDarkFile string `json:"logo_dark_file,omitempty"`
	FaviconFile  string `json:"favicon_file,omitempty"`
}

func brandRow(ctx context.Context, m *partners.Manager, p *partners.Partner) *BrandRow {
	r := &BrandRow{ID: p.ID, PartnerName: p.Name, State: "In use"}
	if p.Brand != nil {
		r.Brand = *p.Brand
		r.LogoFile, r.LogoDarkFile, r.FaviconFile = p.Brand.LogoPath, p.Brand.LogoDarkPath, p.Brand.FaviconPath
	}
	if ok, why := m.WhiteLabelAllowed(ctx, p); !ok {
		r.State = "Not shown: " + why
	} else if r.Name == "" {
		r.State = "Not set: the platform's brand is shown"
	}
	if t := m.DomainTarget(); r.Domain != "" && t != "" {
		r.CNAME = r.Domain + " CNAME " + t
	}
	if r.Domain != "" && r.DomainVerifiedAt.IsZero() {
		var lines []string
		for _, rec := range m.DomainRecords(ctx, r.Domain, r.DomainToken) {
			lines = append(lines, rec.Type+" "+rec.Name+" = "+rec.Value)
		}
		r.DNSRecords = strings.Join(lines, "; ")
	}
	switch {
	case r.Domain == "":
		r.DomainText = "No custom domain"
	case r.DomainVerifiedAt.IsZero():
		r.DomainText = "Waiting for the DNS record"
	case r.DomainError != "":
		r.DomainText = "Verified; our servers couldn't take it on yet (we retry every hour): " + r.DomainError
	case !r.DomainServedAt.IsZero():
		r.DomainText = "Live since " + day(r.DomainServedAt) + ". The certificate is issued on the first visit."
	default:
		r.DomainText = "Verified " + day(r.DomainVerifiedAt)
	}
	return r
}

// brandScreen is a screen of partners' brands: the partner's own (myBrand),
// or a distributor's resellers' (resellerBrands). Both change the brand
// through one form, so a field added to it is on both, for people and AI
// apps.
type brandScreen struct {
	slug, single, plural string
	icon                 string
	sort                 int
	// partners are those whose brands the request may see and change.
	partners func(ctx *filament.Context) ([]*partners.Partner, error)
	// extra are columns before the brand's.
	extra []tables.ColumnRenderer[*BrandRow]
}

// find is one of the screen's partners.
func (s brandScreen) find(ctx *filament.Context, id string) (*partners.Partner, error) {
	if ctx != nil {
		list, err := s.partners(ctx)
		if err != nil {
			return nil, err
		}
		for _, p := range list {
			if p.ID == id {
				return p, nil
			}
		}
	}
	return nil, fmt.Errorf("record not found")
}

// myBrand is where a reseller or distributor sets its white-label brand.
func myBrand(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*BrandRow] {
	return brandResource(m, o, group, brandScreen{slug: "partner-brand", single: "Brand", plural: "Brand", icon: "heroicon-paint-brush", sort: 10,
		partners: func(ctx *filament.Context) ([]*partners.Partner, error) {
			p, err := o.PartnerOf(ctx)
			if err != nil {
				return nil, nil
			}
			return []*partners.Partner{p}, nil
		}})
}

// resellerBrands is where a distributor sets its resellers' brands for them.
func resellerBrands(m *partners.Manager, o AgentOptions, group string) *filament.BaseResource[*BrandRow] {
	return brandResource(m, o, group, brandScreen{slug: "reseller-brands", single: "Reseller brand", plural: "Reseller brands",
		icon: "heroicon-swatch", sort: 4,
		partners: func(ctx *filament.Context) ([]*partners.Partner, error) {
			d, err := o.PartnerOf(ctx)
			if err != nil || d.Kind != partners.Distributor || !d.Status.Live() {
				return nil, nil
			}
			return m.Resellers(ctx.GoContext(), d.ID)
		},
		extra: []tables.ColumnRenderer[*BrandRow]{tables.TextColumn[*BrandRow]("partner_name").Label("Reseller").Weight("bold")}})
}

func brandResource(m *partners.Manager, o AgentOptions, group string, s brandScreen) *filament.BaseResource[*BrandRow] {
	res := filament.NewResource[*BrandRow](s.slug).
		ModelName(s.single).PluralModelName(s.plural).
		NavigationGroup(group).NavigationIcon(s.icon).NavigationSort(s.sort).
		RecordID(func(r *BrandRow) string { return r.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *BrandRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	// AI apps change what the form changes; images by address, as they can't
	// upload to a form
	read, change := o.AI.ability(s.slug+".viewAny"), o.AI.change(s.slug+".update")
	res.MCP(filament.MCPPermission(read), filament.MCPUpdate(change), filament.MCPActions(change, "verify", "serve"),
		filament.MCPFields("tagline", "logo_url", "logo_dark_url", "favicon_url", "font_family", "primary_color", "accent_color", "hide_powered_by",
			"support_email", "support_phone", "email_from_name", "email_from_address", "invoice_footer", "dns_records"),
		filament.MCPHidden("logo_file", "logo_dark_file", "favicon_file"))
	res.Table(func(t *tables.Table[*BrandRow]) *tables.Table[*BrandRow] {
		return t.Columns(append(slices.Clone(s.extra),
			tables.TextColumn[*BrandRow]("name").Label("Brand").Weight("bold"),
			tables.TextColumn[*BrandRow]("state").Label("State"),
			tables.TextColumn[*BrandRow]("domain").Label("Domain"),
			tables.TextColumn[*BrandRow]("domain_text").Label(""),
		)...).Actions(
			tables.ViewAction[*BrandRow](), tables.EditAction[*BrandRow](),
			tables.Action[*BrandRow]("serve").Label("Try again").Icon("heroicon-arrow-path").
				Visible(func(r *BrandRow) bool { return r.DomainError != "" }).
				Handle(func(ctx context.Context, r *BrandRow, _ map[string]any) error {
					p, err := s.find(filament.FromContext(ctx), r.ID)
					if err != nil {
						return err
					}
					p, err = m.ServeDomain(ctx, p.ID)
					if err == nil && p.Brand != nil && p.Brand.DomainError != "" {
						return errors.New(p.Brand.DomainError)
					}
					return pErr(err)
				}).SuccessMessage("Your domain is live"),
			tables.Action[*BrandRow]("verify").Label("Verify domain").Icon("heroicon-check-badge").
				Visible(func(r *BrandRow) bool { return r.Domain != "" && r.DomainVerifiedAt.IsZero() }).
				Handle(func(ctx context.Context, r *BrandRow, _ map[string]any) error {
					p, err := s.find(filament.FromContext(ctx), r.ID)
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
				forms.ImageUpload("logo_file").Label("Logo").Disk(m.BrandDisk()).Directory("partner-brands").MaxSize(1024).
					AcceptedFileTypes("image/png", "image/jpeg", "image/webp").HelperText("Upload one, about 160×32, or give an address below."),
				forms.TextInput("logo_url").Label("…or logo address").HelperText("https://…; used instead of the upload."),
				forms.ImageUpload("logo_dark_file").Label("Logo for dark mode").Disk(m.BrandDisk()).Directory("partner-brands").MaxSize(1024).
					AcceptedFileTypes("image/png", "image/jpeg", "image/webp"),
				forms.TextInput("logo_dark_url").Label("…or dark logo address"),
				forms.ImageUpload("favicon_file").Label("Favicon").Disk(m.BrandDisk()).Directory("partner-brands").MaxSize(256).
					AcceptedFileTypes("image/png", "image/x-icon", "image/vnd.microsoft.icon"),
				forms.TextInput("favicon_url").Label("…or favicon address"),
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
				forms.TextInput("domain").Label("Custom domain").HelperText(customDomainHelp(m)),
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
			infolists.Section("Custom domain").Columns(3).Schema(
				infolists.TextEntry("domain").Label("Domain"), infolists.TextEntry("domain_text").Label("State"),
				infolists.TextEntry("cname").Label("Point it at us (CNAME)").Copyable(),
			),
			infolists.DomainSetup(func(record any) (string, []customdomain.Record) {
				r, ok := record.(*BrandRow)
				if !ok || r.Domain == "" || !r.DomainVerifiedAt.IsZero() {
					return "", nil
				}
				return r.Domain, m.DomainRecords(context.Background(), r.Domain, r.DomainToken)
			}).Then("Come back here and choose Verify domain, the check mark at the top."),
		)
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		p, err := s.find(ctx, id)
		if err != nil {
			return err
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
		for key, dst := range map[string]*string{"logo_file": &b.LogoPath, "logo_dark_file": &b.LogoDarkPath, "favicon_file": &b.FaviconPath} {
			if v, ok := data[key]; ok {
				*dst = firstFile(v)
			}
		}
		if _, err := m.SaveBrand(ctx.GoContext(), p.ID, b, actor(ctx.GoContext())); err != nil {
			return pFieldErr("name", err)
		}
		return nil
	})
	res.OnList(func(ctx *filament.Context, _, _, _ string, page, perPage int, _ map[string]string) ([]*BrandRow, int, error) {
		list, err := s.partners(ctx)
		if err != nil {
			return nil, 0, err
		}
		rows := make([]*BrandRow, len(list))
		for i, p := range list {
			rows[i] = brandRow(ctx.GoContext(), m, p)
		}
		return pageOf(rows, page, perPage), len(rows), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*BrandRow, error) {
		p, err := s.find(ctx, id)
		if err != nil {
			return nil, err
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

// firstFile is an upload field's stored path (a string, or the first of a
// list).
func firstFile(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		if len(x) > 0 {
			return str(x[0])
		}
	case []string:
		if len(x) > 0 {
			return x[0]
		}
	}
	return ""
}

func customDomainHelp(m *partners.Manager) string {
	if t := m.DomainTarget(); t != "" {
		return "e.g. portal.yourcompany.com. Save, then open View: it shows the DNS records to add, one of them pointing the domain at " + t + "."
	}
	return "e.g. portal.yourcompany.com. Save, then open View: it shows the DNS records to add."
}
