package panels

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
)

// AddonRow is a feature add-on as the super-admin panel shows it.
type AddonRow struct {
	*saas.Addon
	Currency   string  `json:"currency"`
	Monthly    float64 `json:"monthly"`
	Yearly     float64 `json:"yearly"`
	Once       float64 `json:"once"`
	PricesText string  `json:"prices_text"`
	FeatText   string  `json:"features_text"`
}

func addonRow(a *saas.Addon) *AddonRow {
	r := &AddonRow{Addon: a, Currency: "USD"}
	var parts []string
	for cur, pr := range a.Prices {
		if r.Currency == "USD" || cur != "" {
			r.Currency = cur
		}
		if pr.Monthly > 0 {
			r.Monthly = float64(pr.Monthly) / 100.0
			parts = append(parts, fmt.Sprintf("%s %.2f/mo", cur, r.Monthly))
		}
		if pr.Yearly > 0 {
			r.Yearly = float64(pr.Yearly) / 100.0
			parts = append(parts, fmt.Sprintf("%s %.2f/yr", cur, r.Yearly))
		}
		if pr.Once > 0 {
			r.Once = float64(pr.Once) / 100.0
			parts = append(parts, fmt.Sprintf("%s %.2f once", cur, r.Once))
		}
	}
	r.PricesText = strings.Join(parts, " · ")
	if len(a.Features) > 0 {
		raw, _ := json.Marshal(a.Features)
		r.FeatText = string(raw)
	}
	return r
}

// AddonsResource is the super-admin "Add-ons" resource for managing
// per-feature add-ons and their monthly/yearly or one-time prices.
func AddonsResource(b *saas.Billing) *filament.BaseResource[*AddonRow] {
	res := filament.NewResource[*AddonRow]("addons").
		ModelName("Add-on").PluralModelName("Add-ons").
		NavigationGroup(Group).NavigationIcon("heroicon-squares-plus").NavigationSort(11).
		RecordID(func(a *AddonRow) string { return a.ID }).
		CanDelete(func(*filament.Context, *AddonRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })

	res.Table(func(t *tables.Table[*AddonRow]) *tables.Table[*AddonRow] {
		return t.Columns(
			tables.TextColumn[*AddonRow]("key").Label("Key"),
			tables.TextColumn[*AddonRow]("name").Label("Name").Weight("bold"),
			tables.TextColumn[*AddonRow]("prices_text").Label("Pricing"),
			tables.IconColumn[*AddonRow]("public").Label("Public").Boolean(),
			tables.IconColumn[*AddonRow]("archived").Label("Archived").Boolean(),
		).Actions(tables.EditAction[*AddonRow]())
	})

	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("Add-on").Columns(2).Schema(
				forms.TextInput("key").Label("Key").Required(),
				forms.TextInput("name").Label("Name").Required(),
				forms.Textarea("description").Label("Description"),
				forms.TextInput("currency").Label("Currency").Default("LKR").MaxLength(3),
				forms.TextInput("monthly").Label("Monthly price").Numeric().Default("0"),
				forms.TextInput("yearly").Label("Yearly price").Numeric().Default("0"),
				forms.TextInput("once").Label("One-time price").Numeric().Default("0").
					HelperText("Paid once instead of monthly or yearly. The customer keeps the add-on."),
				forms.TextInput("sort").Label("Order").Numeric().Default("0"),
				forms.Toggle("public").Label("Public").Default(true),
				forms.Toggle("archived").Label("Archived"),
			),
			forms.Section("Features JSON").Description(`Feature map granted by this add-on, e.g. {"plan.ecommerce": true}`).Schema(
				forms.Textarea("features_text").Label("Features (JSON)"),
			),
		)
	})

	save := func(ctx context.Context, id string, data map[string]any) error {
		cur := strings.ToUpper(strings.TrimSpace(str(data["currency"])))
		if len(cur) != 3 {
			cur = "LKR"
		}
		mo, _ := strconv.ParseFloat(str(data["monthly"]), 64)
		yr, _ := strconv.ParseFloat(str(data["yearly"]), 64)
		once, _ := strconv.ParseFloat(str(data["once"]), 64)
		sortOrd, _ := strconv.Atoi(str(data["sort"]))
		var feats map[string]any
		if raw := strings.TrimSpace(str(data["features_text"])); raw != "" {
			if err := json.Unmarshal([]byte(raw), &feats); err != nil {
				return fieldErr("features_text", err)
			}
		}
		a := &saas.Addon{
			ID:          id,
			Key:         str(data["key"]),
			Name:        str(data["name"]),
			Description: str(data["description"]),
			Features:    feats,
			Prices: map[string]saas.AddonPrice{
				cur: {Currency: cur, Monthly: int64(mo*100 + 0.5), Yearly: int64(yr*100 + 0.5), Once: int64(once*100 + 0.5)},
			},
			Public:   truthy(data["public"]),
			Archived: truthy(data["archived"]),
			Sort:     sortOrd,
		}
		_, err := b.SaveAddon(ctx, a)
		if err != nil {
			return fieldErr("key", err)
		}
		return nil
	}

	res.OnCreate(func(ctx *filament.Context, data map[string]any) error {
		return save(ctx.GoContext(), "", data)
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		return save(ctx.GoContext(), id, data)
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, _ map[string]string) ([]*AddonRow, int, error) {
		list, err := b.Addons(ctx.GoContext())
		if err != nil {
			return nil, 0, err
		}
		var out []*AddonRow
		for _, a := range list {
			if search != "" && !strings.Contains(strings.ToLower(a.Key+" "+a.Name), strings.ToLower(search)) {
				continue
			}
			out = append(out, addonRow(a))
		}
		return pageSlice(out, page, perPage), len(out), nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*AddonRow, error) {
		a, err := b.Addon(ctx.GoContext(), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return addonRow(a), nil
	})
	return res
}

func pageSlice[T any](items []T, page, perPage int) []T {
	if perPage <= 0 {
		return items
	}
	if page < 1 {
		page = 1
	}
	from := (page - 1) * perPage
	if from >= len(items) {
		return nil
	}
	return items[from:min(from+perPage, len(items))]
}

func addonOptions(b *saas.Billing, publicOnly bool) forms.OptionsFunc {
	return func(ctx context.Context) []forms.Option {
		list, err := b.Addons(ctx)
		if err != nil {
			return nil
		}
		var out []forms.Option
		for _, a := range list {
			if a.Archived || (publicOnly && (!a.Public || a.OneTime())) {
				continue
			}
			out = append(out, forms.Option{Value: a.Key, Label: a.Name, Description: addonRow(a).PricesText})
		}
		return out
	}
}

func parseAddonKeys(v any) []string {
	switch x := v.(type) {
	case nil:
		return nil
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, it := range x {
			if s := strings.TrimSpace(fmt.Sprint(it)); s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		x = strings.TrimSpace(x)
		if x == "" {
			return nil
		}
		if strings.HasPrefix(x, "[") {
			var arr []string
			if json.Unmarshal([]byte(x), &arr) == nil {
				return arr
			}
		}
		var out []string
		for _, part := range strings.Split(x, ",") {
			if p := strings.TrimSpace(part); p != "" {
				out = append(out, p)
			}
		}
		return out
	default:
		return nil
	}
}
