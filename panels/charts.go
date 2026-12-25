package panels

import (
	"math"
	"sort"
	"strconv"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/widgets"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// The billing charts of a super admin dashboard. Admin does not add them:
// put the ones you want on the panel, with your own Span, Order and Visible:
//
//	p.Widgets(panels.CollectedChart(b), panels.GrowthChart(b), panels.PlansChart(b))

var monthFilters = map[string]string{"6": "6 months", "12": "12 months"}

// chartColours tell the series of one chart apart.
var chartColours = []string{"#059669", "#4F46E5", "#D97706", "#0891B2", "#DB2777", "#65A30D"}

func monthChart(heading, id string, b *saas.Billing, data func([]saas.Month) []widgets.ChartDataset) *widgets.ChartWidget {
	return widgets.NewChartWidget(heading, widgets.ChartTypeBar).WidgetID(id).
		Filters(monthFilters).FilterOrder("6", "12").DefaultFilter("12").
		FilterData(func(ctx *filament.Context, filter string) widgets.ChartData {
			n := 12
			if _, ok := monthFilters[filter]; ok {
				n, _ = strconv.Atoi(filter)
			}
			if ctx == nil {
				return widgets.ChartData{}
			}
			months, err := b.History(ctx.GoContext(), n)
			if err != nil {
				return widgets.ChartData{}
			}
			labels := make([]string, len(months))
			for i, m := range months {
				labels[i] = m.Start.Format("Jan 2006")
			}
			return widgets.ChartData{Labels: labels, Datasets: data(months)}
		})
}

// CollectedChart is the money customers paid on the platform's invoices each
// month, one series per currency.
func CollectedChart(b *saas.Billing) *widgets.ChartWidget {
	return monthChart("Money collected", "saas-collected", b, func(months []saas.Month) []widgets.ChartDataset {
		seen := map[string]bool{}
		var currencies []string
		for _, m := range months {
			for c := range m.Collected {
				if !seen[c] {
					seen[c], currencies = true, append(currencies, c)
				}
			}
		}
		sort.Strings(currencies)
		sets := make([]widgets.ChartDataset, len(currencies))
		for i, c := range currencies {
			colour := chartColours[i%len(chartColours)]
			sets[i] = widgets.ChartDataset{Label: c, BackgroundColor: colour, BorderColor: colour, Data: make([]float64, len(months))}
			for j, m := range months {
				sets[i].Data[j] = majorUnits(m.Collected[c], c)
			}
		}
		return sets
	}).Description("Subscription invoices paid, by month").Money()
}

// GrowthChart is the subscriptions started and lost each month.
func GrowthChart(b *saas.Billing) *widgets.ChartWidget {
	return monthChart("New and lost subscriptions", "saas-growth", b, func(months []saas.Month) []widgets.ChartDataset {
		started := widgets.ChartDataset{Label: "New", BackgroundColor: "#059669", BorderColor: "#059669"}
		lost := widgets.ChartDataset{Label: "Canceled or ended", BackgroundColor: "#DC2626", BorderColor: "#DC2626"}
		for _, m := range months {
			started.Data = append(started.Data, float64(m.New))
			lost.Data = append(lost.Data, float64(m.Churned))
		}
		return []widgets.ChartDataset{started, lost}
	}).Description("New ones include trials")
}

// PlansChart is the live subscriptions by plan.
func PlansChart(b *saas.Billing) *widgets.ChartWidget {
	return widgets.NewChartWidget("Subscriptions by plan", widgets.ChartTypeDoughnut).WidgetID("saas-plans").
		Description("Trials included").Span(1).
		Data(func(ctx *filament.Context) widgets.ChartData {
			if ctx == nil {
				return widgets.ChartData{}
			}
			counts, err := b.PlanCounts(ctx.GoContext())
			if err != nil {
				return widgets.ChartData{}
			}
			set := widgets.ChartDataset{Label: "Subscriptions"}
			var labels []string
			for _, c := range counts {
				labels, set.Data = append(labels, c.Plan.Name), append(set.Data, float64(c.Live))
			}
			return widgets.ChartData{Labels: labels, Datasets: []widgets.ChartDataset{set}}
		})
}

// majorUnits is an amount in minor units as a number of major units.
func majorUnits(amount int64, currency string) float64 {
	return float64(amount) / math.Pow10(payment.Exponent(currency))
}
