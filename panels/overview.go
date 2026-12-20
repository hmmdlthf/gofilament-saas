package panels

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/widgets"
)

// funnelWidget is the joining funnel of the last 90 days, per kind.
func funnelWidget(m *partners.Manager) *widgets.TableWidget {
	return widgets.NewTableWidget("Partner funnel").Description("Last 90 days").
		Columns(
			widgets.TableWidgetColumn{Name: "kind", Label: "Kind"},
			widgets.TableWidgetColumn{Name: "invited", Label: "Invited", Format: "number"},
			widgets.TableWidgetColumn{Name: "applied", Label: "Applied", Format: "number"},
			widgets.TableWidgetColumn{Name: "approved", Label: "Approved", Format: "number"},
			widgets.TableWidgetColumn{Name: "active", Label: "Active", Format: "number"},
		).
		Rows(func(ctx *filament.Context) []map[string]any {
			f, err := m.Funnel(ctx.GoContext(), m.Now().Add(-90*24*time.Hour))
			if err != nil {
				return nil
			}
			var rows []map[string]any
			for _, x := range f {
				rows = append(rows, map[string]any{"kind": x.Kind.Label(), "invited": x.Invited, "applied": x.Applied,
					"approved": x.Approved, "active": x.Active})
			}
			return rows
		})
}

var attentionLabels = map[string]string{partners.AttentionApplication: "Application", partners.AttentionOnboarding: "Onboarding",
	partners.AttentionInvitation: "Invitation", partners.AttentionAgreement: "Agreement", partners.AttentionBalance: "Balance"}

// attentionWidget lists what the partner team should look at.
func attentionWidget(m *partners.Manager) *widgets.TableWidget {
	return widgets.NewTableWidget("Needs attention").EmptyText("Nothing waiting.").
		Columns(
			widgets.TableWidgetColumn{Name: "what", Label: "What"},
			widgets.TableWidgetColumn{Name: "name", Label: "Partner"},
			widgets.TableWidgetColumn{Name: "text", Label: "Details"},
			widgets.TableWidgetColumn{Name: "since", Label: "Since"},
		).
		Rows(func(ctx *filament.Context) []map[string]any {
			list, err := m.NeedsAttention(ctx.GoContext())
			if err != nil {
				return nil
			}
			var rows []map[string]any
			for _, a := range list {
				url := resourceLink(ctx, "partners/"+a.PartnerID)
				switch {
				case a.What == partners.AttentionApplication:
					url = resourceLink(ctx, "partner-applications/"+a.PartnerID)
				case a.InviteID != "":
					url = resourceLink(ctx, "partner-invites/"+a.InviteID)
				}
				rows = append(rows, map[string]any{"what": attentionLabels[a.What], "name": a.Name, "text": a.Text,
					"since": a.Since.Format("2 Jan 2006"), widgets.RowURL: url})
			}
			return rows
		})
}

// resourceLink is a link the panel opens in place: its path, then
// "/resources/" and the resource (and record). A "#/" link only works as a
// page address, not when the panel opens it.
func resourceLink(ctx *filament.Context, path string) string {
	return strings.TrimRight(ctx.Panel().GetPath(), "/") + "/resources/" + path
}

// pageAddress is a resource's page as an address, for a browser sent there
// from outside (a gateway's return): the Flutter client routes by the "#/"
// fragment; the web engine serves the resource at <panel>/<slug>
// (/resources/<slug> is only an alias some panels have).
func pageAddress(ctx *filament.Context, path string) string {
	base := strings.TrimRight(ctx.Panel().GetPath(), "/")
	if ctx.Panel().IsFlutter() {
		return base + "/#/resources/" + path
	}
	return base + "/" + path
}

func joinDays(d []int) string {
	parts := make([]string, len(d))
	for i, n := range d {
		parts[i] = strconv.Itoa(n)
	}
	return strings.Join(parts, ", ")
}

// parseDays reads "3, 7" (blank: none, so the defaults).
func parseDays(s string) ([]int, error) {
	var out []int
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' }) {
		n, err := strconv.Atoi(f)
		if err != nil || n <= 0 {
			return nil, errors.New("enter whole days separated by commas, e.g. 3, 7")
		}
		out = append(out, n)
	}
	return out, nil
}
