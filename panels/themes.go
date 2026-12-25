package panels

import (
	"cmp"
	"strings"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/panelthemes"
	"github.com/hmmdlthf/golaravel/pkg/paneltheme"
)

// ThemeOptions let partners choose their panels' look (AgentOptions.Themes).
// The fields mean what they do in panelthemes.Config; the account is the
// partner's org.
type ThemeOptions struct {
	Themes *panelthemes.Themes
	// CanManage decides who may change a theme (nil: everyone in the panel).
	CanManage func(ctx *filament.Context) bool
	// Write makes a theme with AI (nil: no AI button), CanWrite who sees it.
	Write    func(ctx *filament.Context, account string, b paneltheme.Brief) (paneltheme.Idea, error)
	CanWrite func(ctx *filament.Context) bool
	// Inherited is how the panel looks without a theme of its own.
	Inherited func(ctx *filament.Context) paneltheme.Theme
	// Changed drops cached brands.
	Changed func()
}

// ThemeResources are the theme screens. Customers is nil for agents.
type ThemeResources struct {
	Themes    *filament.BaseResource[*panelthemes.ThemeRow]
	Customers *filament.BaseResource[*panelthemes.CustomerRow]
}

// addThemes adds the screens to a partner's panel. A reseller's customers
// are the ones attributed to it now; a distributor's are its resellers.
func addThemes(p *filament.Panel, m *partners.Manager, o AgentOptions, kind partners.Kind) ThemeResources {
	t := o.Themes
	if t == nil || t.Themes == nil {
		return ThemeResources{}
	}
	mine := func(ctx *filament.Context) *partners.Partner {
		pt, err := o.PartnerOf(ctx)
		if err != nil || pt.TenantID == "" {
			return nil
		}
		return pt
	}
	cfg := panelthemes.Config{Themes: t.Themes, CanManage: t.CanManage, Write: t.Write, CanWrite: t.CanWrite, Inherited: t.Inherited,
		Changed: t.Changed, Group: cmp.Or(o.NavigationGroup, "My program"),
		Account: func(ctx *filament.Context) string {
			if pt := mine(ctx); pt != nil {
				return pt.TenantID
			}
			return ""
		},
		Brand: func(ctx *filament.Context) paneltheme.Brief {
			pt := mine(ctx)
			if pt == nil {
				return paneltheme.Brief{}
			}
			b := paneltheme.Brief{Business: pt.Name}
			if pt.Brand != nil {
				b.Business, b.Primary, b.Accent = cmp.Or(pt.Brand.Name, pt.Name), pt.Brand.PrimaryColor, pt.Brand.AccentColor
			}
			return b
		},
	}
	switch kind {
	case partners.Reseller:
		cfg.Customers = themeCustomers(m, mine)
	case partners.Distributor:
		cfg.Customers = themeResellers(m, mine)
	}
	s, err := panelthemes.NewScreens(cfg)
	if err != nil {
		panic(err) // Themes and Account are set above
	}
	r := ThemeResources{Themes: s.Themes()}
	p.Resource(r.Themes)
	if cfg.Customers != nil {
		r.Customers = s.CustomerThemes()
		p.Resource(r.Customers)
	}
	return r
}

func themeCustomers(m *partners.Manager, mine func(*filament.Context) *partners.Partner) *panelthemes.Customers {
	row := func(ctx *filament.Context, a *partners.Attribution) panelthemes.Customer {
		c := panelthemes.Customer{ID: a.TenantID, Name: cmp.Or(a.CustomerLabel, a.TenantID)}
		if b := m.Billing(); b != nil {
			if bc, err := b.CustomerByTenant(ctx.GoContext(), a.TenantID); err == nil && bc.Name != "" {
				c.Name = bc.Name
			}
		}
		return c
	}
	return &panelthemes.Customers{
		List: func(ctx *filament.Context, search string, page, perPage int) ([]panelthemes.Customer, int, error) {
			pt := mine(ctx)
			if pt == nil {
				return nil, 0, nil
			}
			list, n, err := m.Attributions(ctx.GoContext(), partners.AttributionQuery{PartnerID: pt.ID, Live: true, Search: search, Page: page, PerPage: perPage})
			if err != nil {
				return nil, 0, pErr(err)
			}
			out := make([]panelthemes.Customer, 0, len(list))
			for _, a := range list {
				out = append(out, row(ctx, a))
			}
			return out, n, nil
		},
		Find: func(ctx *filament.Context, id string) (panelthemes.Customer, error) {
			pt := mine(ctx)
			if pt == nil {
				return panelthemes.Customer{}, errNoPartner
			}
			a, err := m.AttributionFor(ctx.GoContext(), id)
			if err != nil || a.PartnerID != pt.ID {
				return panelthemes.Customer{}, panelthemes.ErrNotFound
			}
			return row(ctx, a), nil
		},
	}
}

func themeResellers(m *partners.Manager, mine func(*filament.Context) *partners.Partner) *panelthemes.Customers {
	return &panelthemes.Customers{
		One: "Reseller", Many: "Resellers",
		List: func(ctx *filament.Context, search string, page, perPage int) ([]panelthemes.Customer, int, error) {
			pt := mine(ctx)
			if pt == nil {
				return nil, 0, nil
			}
			list, err := m.Resellers(ctx.GoContext(), pt.ID)
			if err != nil {
				return nil, 0, pErr(err)
			}
			var out []panelthemes.Customer
			for _, r := range list {
				if r.TenantID != "" && strings.Contains(strings.ToLower(r.Name), strings.ToLower(strings.TrimSpace(search))) {
					out = append(out, panelthemes.Customer{ID: r.TenantID, Name: r.Name})
				}
			}
			return pageOf(out, page, perPage), len(out), nil
		},
		Find: func(ctx *filament.Context, id string) (panelthemes.Customer, error) {
			pt := mine(ctx)
			if pt == nil {
				return panelthemes.Customer{}, errNoPartner
			}
			r, err := m.PartnerByTenant(ctx.GoContext(), id)
			if err != nil || r.ParentID != pt.ID {
				return panelthemes.Customer{}, panelthemes.ErrNotFound
			}
			return panelthemes.Customer{ID: r.TenantID, Name: r.Name}, nil
		},
	}
}
