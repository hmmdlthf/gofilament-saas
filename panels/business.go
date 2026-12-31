package panels

import (
	"errors"
	"net/mail"
	"strings"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/tables"
)

// BusinessSlug is the screen of the platform's own business details.
const BusinessSlug = "business-details"

const businessID = "business"

// BusinessRow is the one record of that screen.
type BusinessRow struct {
	ID string `json:"id"`
	saas.Business
	// Shown is the name, or that it is missing.
	Shown  string `json:"shown"`
	Status string `json:"status"`
}

// BusinessResource is where staff fill in who runs the platform: its
// registered name, number and address (saas.Business).
func BusinessResource(b *saas.Billing) *filament.BaseResource[*BusinessRow] {
	res := filament.NewResource[*BusinessRow](BusinessSlug).
		ModelName("Business details").PluralModelName("Business details").
		NavigationGroup(Group).NavigationIcon("heroicon-building-office").NavigationSort(90).
		RecordID(func(r *BusinessRow) string { return r.ID }).
		CanCreate(func(*filament.Context) bool { return false }).
		CanDelete(func(*filament.Context, *BusinessRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.Form(func(f *forms.Form) *forms.Form {
		return f.Schema(
			forms.Section("The business behind the platform").
				Description("Invoices, agreements and legal pages name it. Papers made before a change stay as they were.").Columns(2).Schema(
				forms.TextInput("name").Label("Registered name").Required().MaxLength(200).
					HelperText("As in its registration. If you trade as a person, your own full name."),
				forms.TextInput("number").Label("Registration number").MaxLength(100).
					HelperText("Leave it empty if the business isn't registered."),
				forms.Textarea("address").Label("Registered address").Required().Rows(3).ColumnSpan(2),
				forms.TextInput("tax_id").Label("Tax number").MaxLength(100).HelperText("VAT or GST, printed on invoices. Leave it empty without one."),
				forms.TextInput("email").Label("Email for legal questions").Email().MaxLength(200),
			),
		)
	})
	res.Table(func(t *tables.Table[*BusinessRow]) *tables.Table[*BusinessRow] {
		return t.Columns(
			tables.TextColumn[*BusinessRow]("shown").Label("Registered name").Weight("bold"),
			tables.TextColumn[*BusinessRow]("number").Label("Registration number"),
			tables.TextColumn[*BusinessRow]("address").Label("Registered address"),
			tables.BadgeColumn[*BusinessRow]("status").Label("Status").
				Colors(map[string]string{"Complete": "success", "To fill in": "warning"}),
		).Actions(tables.EditAction[*BusinessRow]())
	})
	find := func(ctx *filament.Context) (*BusinessRow, error) {
		d, err := b.Business(ctx.GoContext())
		if err != nil {
			return nil, err
		}
		r := &BusinessRow{ID: businessID, Business: d, Shown: d.Name, Status: "Complete"}
		if d.Name == "" {
			r.Shown = "Not filled in"
		}
		if !d.Complete() {
			r.Status = "To fill in"
		}
		return r, nil
	}
	res.OnList(func(ctx *filament.Context, _, _, _ string, _, _ int, _ map[string]string) ([]*BusinessRow, int, error) {
		r, err := find(ctx)
		if err != nil {
			return nil, 0, err
		}
		return []*BusinessRow{r}, 1, nil
	})
	res.OnFind(func(ctx *filament.Context, id string) (*BusinessRow, error) {
		if id != businessID {
			return nil, filament.ErrRecordNotFound
		}
		return find(ctx)
	})
	res.OnUpdate(func(ctx *filament.Context, id string, data map[string]any) error {
		if id != businessID {
			return filament.ErrRecordNotFound
		}
		d, err := b.Business(ctx.GoContext())
		if err != nil {
			return err
		}
		for field, at := range map[string]*string{"name": &d.Name, "number": &d.Number, "address": &d.Address, "tax_id": &d.TaxID, "email": &d.Email} {
			if v, ok := data[field]; ok {
				*at = strings.TrimSpace(str(v))
			}
		}
		if d.Name == "" {
			return fieldErr("name", errors.New("Fill in the registered name."))
		}
		if d.Address == "" {
			return fieldErr("address", errors.New("Fill in the registered address."))
		}
		if d.Email != "" {
			if a, err := mail.ParseAddress(d.Email); err != nil || a.Address != d.Email {
				return fieldErr("email", errors.New("This is not an email address."))
			}
		}
		return plainErr(b.SaveBusiness(ctx.GoContext(), d))
	})
	return res
}
