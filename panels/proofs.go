package panels

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
	"github.com/golaravel/gofilament/pkg/filament"
	"github.com/golaravel/gofilament/pkg/forms"
	"github.com/golaravel/gofilament/pkg/infolists"
	"github.com/golaravel/gofilament/pkg/tables"
	"github.com/hmmdlthf/golaravel/pkg/invoice/proofs"
	"github.com/hmmdlthf/golaravel/pkg/payment"
)

// PaymentsSlug is the slug of "Payments to confirm", for menus and links.
const PaymentsSlug = "invoice-payments"

// receiptTTL is how long the links to receipts work.
const receiptTTL = 30 * time.Minute

// ProofRow is a payment a customer reported on an invoice.
type ProofRow struct {
	ID            string    `json:"id"`
	InvoiceNumber string    `json:"invoice_number"`
	CustomerName  string    `json:"customer_name"`
	AmountText    string    `json:"amount_text"`
	AcceptedText  string    `json:"accepted_text"`
	Reference     string    `json:"reference"`
	Status        string    `json:"status"`
	Reason        string    `json:"reason"`
	Submitted     string    `json:"submitted"`
	SubmittedBy   string    `json:"submitted_by"`
	Reviewed      string    `json:"reviewed"`
	ReviewedBy    string    `json:"reviewed_by"`
	Photo         string    `json:"photo"`  // the first receipt that is a photo
	Photos        []Receipt `json:"photos"` // all of them
	Files         string    `json:"files"`  // the names of every receipt
	Receipts      []Receipt `json:"-"`
}

// Receipt is a file sent with a payment.
type Receipt struct {
	Name string `json:"name"`
	URL  string `json:"photo"`
}

var proofLabels = map[string]string{"pending": "To confirm", "accepted": "Confirmed", "rejected": "Rejected"}

// what the customer who sent it reads
var myProofLabels = map[string]string{"pending": "Waiting to be confirmed", "accepted": "Confirmed", "rejected": "Rejected"}

var proofColors = map[string]string{"pending": "warning", "accepted": "success", "rejected": "danger"}

func proofRow(m *proofs.Manager, p *proofs.Proof) *ProofRow {
	r := &ProofRow{ID: p.ID, InvoiceNumber: p.InvoiceNumber, CustomerName: p.CustomerName, Reference: p.Reference,
		AmountText: payment.FormatMoney(p.Amount, p.Currency), Status: string(p.Status), Reason: p.Reason,
		Submitted: p.SubmittedAt.Format(timeLayout), SubmittedBy: p.SubmittedBy, ReviewedBy: p.ReviewedBy}
	if p.Status == proofs.Accepted {
		r.AcceptedText = payment.FormatMoney(p.AcceptedAmount, p.Currency)
	}
	if !p.ReviewedAt.IsZero() {
		r.Reviewed = p.ReviewedAt.Format(timeLayout)
	}
	var names []string
	for _, f := range p.Files {
		u := m.FileURL(f, receiptTTL)
		if u == "" {
			continue
		}
		rc := Receipt{Name: f.Name, URL: u}
		r.Receipts, names = append(r.Receipts, rc), append(names, f.Name)
		if strings.HasPrefix(f.ContentType, "image/") {
			r.Photos = append(r.Photos, rc)
		}
	}
	if len(r.Photos) > 0 {
		r.Photo = r.Photos[0].URL
	}
	r.Files = strings.Join(names, ", ")
	return r
}

// proofActions open the receipts and, for staff allowed by may, confirm or
// reject the payment. Confirming records the payment on the invoice, so nobody
// types it in by hand.
func proofActions(m *proofs.Manager, may func(ctx context.Context) bool) []*tables.TableAction[*ProofRow] {
	var acts []*tables.TableAction[*ProofRow]
	for i := range m.MaxFiles() {
		label := "Open receipt"
		if i > 0 {
			label += " " + strconv.Itoa(i+1)
		}
		acts = append(acts, tables.Action[*ProofRow]("receipt_"+strconv.Itoa(i+1)).Label(label).Icon("heroicon-photo").
			Visible(func(r *ProofRow) bool { return len(r.Receipts) > i }).
			URL(func(r *ProofRow) string {
				if len(r.Receipts) <= i {
					return ""
				}
				return r.Receipts[i].URL
			}))
	}
	if may == nil {
		return acts
	}
	pending := func(r *ProofRow) bool { return r.Status == string(proofs.Pending) }
	allowed := func(ctx context.Context, _ *ProofRow) bool { return may(ctx) }
	return append(acts,
		tables.Action[*ProofRow]("confirm").Label("Confirm").Icon("heroicon-check-circle").Color("success").
			Visible(pending).Authorize(allowed).
			ModalHeading("Confirm this payment?").
			ModalDescription("Confirm once the money is in your account. The payment is recorded on the invoice.").
			Form(func(f *forms.Form) *forms.Form {
				return f.Schema(forms.TextInput("amount").Label("Amount received").
					HelperText("Leave empty if it is the amount the customer entered."))
			}).
			Handle(func(ctx context.Context, r *ProofRow, data map[string]any) error {
				p, err := m.Proof(saas.InvoiceContext(ctx), r.ID)
				if err != nil {
					return plainErr(err)
				}
				var amount int64
				if a := strings.ReplaceAll(str(data["amount"]), ",", ""); a != "" {
					if amount, err = payment.ParseDecimal(a, p.Currency); err != nil || amount <= 0 {
						return fieldErr("amount", errors.New("enter an amount, e.g. 350.00"))
					}
				}
				_, err = m.Accept(saas.InvoiceContext(ctx), r.ID, amount, actor(ctx))
				return plainErr(err)
			}).SuccessMessage("Payment confirmed"),
		tables.Action[*ProofRow]("reject").Label("Reject").Icon("heroicon-x-circle").Color("danger").
			Visible(pending).Authorize(allowed).
			ModalHeading("Reject this payment?").
			ModalDescription("Nothing is recorded on the invoice. The customer sees why and can send the payment again.").
			Form(func(f *forms.Form) *forms.Form {
				return f.Schema(forms.Textarea("reason").Label("Why (the customer sees this)").Rows(2).Required())
			}).
			Handle(func(ctx context.Context, r *ProofRow, data map[string]any) error {
				_, err := m.Reject(saas.InvoiceContext(ctx), r.ID, str(data["reason"]), actor(ctx))
				return plainErr(err)
			}).SuccessMessage("Payment rejected"),
	)
}

func pageOffset(page, perPage int) int { return max(page-1, 0) * max(perPage, 0) }

// invoiceProofs is the "Payments" tab of an invoice: what the customer
// reported, with the receipts. may is nil for the customer's own view. An
// invoice can't be edited, so the tab's actions check may alone.
func invoiceProofs(m *proofs.Manager, may func(ctx context.Context) bool) filament.RelationManager {
	labels := proofLabels
	if may == nil {
		labels = myProofLabels
	}
	rm := filament.NewRelationManager[*ProofRow]("payments", "Payments sent").
		Icon("heroicon-banknotes").RecordID(func(r *ProofRow) string { return r.ID }).
		Table(func(t *tables.Table[*ProofRow]) *tables.Table[*ProofRow] {
			return t.Columns(
				tables.ImageColumn[*ProofRow]("photo").Label("Receipt"),
				tables.TextColumn[*ProofRow]("amount_text").Label("Amount").Weight("bold"),
				tables.TextColumn[*ProofRow]("reference").Label("Reference").Copyable(),
				tables.BadgeColumn[*ProofRow]("status").Label("Status").Labels(labels).Colors(proofColors),
				tables.TextColumn[*ProofRow]("submitted").Label("Sent"),
				tables.TextColumn[*ProofRow]("accepted_text").Label("Confirmed for"),
				tables.TextColumn[*ProofRow]("reason").Label("Why rejected"),
			).Actions(proofActions(m, may)...)
		})
	rm.OnList(func(ctx *filament.Context, parentID, search, _, _ string, page, perPage int) ([]*ProofRow, int, error) {
		return listProofs(ctx, m, proofs.Query{InvoiceIDs: []string{parentID}, Search: search, Limit: perPage, Offset: pageOffset(page, perPage)})
	})
	rm.OnFind(func(ctx *filament.Context, parentID, id string) (*ProofRow, error) {
		p, err := m.Proof(saas.InvoiceContext(ctx.GoContext()), id)
		if err != nil || p.InvoiceID != parentID {
			return nil, fmt.Errorf("record not found")
		}
		return proofRow(m, p), nil
	})
	return rm.ActionsOnReadOnlyParents()
}

func listProofs(ctx *filament.Context, m *proofs.Manager, q proofs.Query) ([]*ProofRow, int, error) {
	list, n, err := m.Proofs(saas.InvoiceContext(ctx.GoContext()), q)
	if err != nil {
		return nil, 0, err
	}
	rows := make([]*ProofRow, len(list))
	for i, p := range list {
		rows[i] = proofRow(m, p)
	}
	return rows, n, nil
}

// may answers whether the user may see a resource's records, for the actions
// on them.
func mayFor[T any](res *filament.BaseResource[T]) func(ctx context.Context) bool {
	return func(ctx context.Context) bool {
		fc := filament.FromContext(ctx)
		return fc != nil && res.CanViewAnyRecords(fc)
	}
}

// PaymentsResource is the staff's "Payments to confirm": the payments
// customers reported on every invoice, those waiting first. It needs
// saas.Options.Proofs. Who may see it may also confirm and reject.
func PaymentsResource(b *saas.Billing) *filament.BaseResource[*ProofRow] {
	m := b.Proofs()
	res := filament.NewResource[*ProofRow](PaymentsSlug).
		ModelName("Payment").PluralModelName("Payments to confirm").
		NavigationGroup(Group).NavigationIcon("heroicon-banknotes").NavigationSort(13).
		RecordID(func(r *ProofRow) string { return r.ID }).Pagination(25).
		CanCreate(func(*filament.Context) bool { return false }).
		CanEdit(func(*filament.Context, *ProofRow) bool { return false }).
		CanDelete(func(*filament.Context, *ProofRow) bool { return false }).
		CanDeleteAny(func(*filament.Context) bool { return false })
	res.NavigationBadge(func(ctx *filament.Context) string {
		_, n, err := m.Proofs(saas.InvoiceContext(ctx.GoContext()), proofs.Query{Status: proofs.Pending, Limit: 1})
		if err != nil || n == 0 {
			return ""
		}
		return strconv.Itoa(n)
	})
	res.Table(func(t *tables.Table[*ProofRow]) *tables.Table[*ProofRow] {
		return t.Columns(
			tables.ImageColumn[*ProofRow]("photo").Label("Receipt"),
			tables.TextColumn[*ProofRow]("customer_name").Label("Customer").Weight("bold").Searchable(),
			tables.TextColumn[*ProofRow]("invoice_number").Label("Invoice").Searchable(),
			tables.TextColumn[*ProofRow]("amount_text").Label("Amount"),
			tables.TextColumn[*ProofRow]("reference").Label("Reference").Copyable().Searchable(),
			tables.BadgeColumn[*ProofRow]("status").Label("Status").Labels(proofLabels).Colors(proofColors),
			tables.TextColumn[*ProofRow]("submitted").Label("Sent"),
			tables.TextColumn[*ProofRow]("reason").Label("Why rejected").Toggleable().ToggledHiddenByDefault(),
		).Filters(
			tables.SelectFilter("status").Label("Status").Options(proofLabels),
		).Actions(append([]*tables.TableAction[*ProofRow]{tables.ViewAction[*ProofRow]()}, proofActions(m, mayFor(res))...)...)
	})
	res.Infolist(func(i *infolists.Infolist) *infolists.Infolist {
		return i.Schema(
			infolists.Section("Payment").Columns(3).Schema(
				infolists.TextEntry("customer_name").Label("Customer").Weight("bold"),
				infolists.TextEntry("invoice_number").Label("Invoice").Copyable(),
				infolists.BadgeEntry("status").Labels(proofLabels).Colors(proofColors),
				infolists.TextEntry("amount_text").Label("Amount").Weight("bold"),
				infolists.TextEntry("reference").Label("Reference").Copyable(),
				infolists.TextEntry("submitted").Label("Sent"),
				infolists.TextEntry("submitted_by").Label("Sent by"),
				infolists.TextEntry("accepted_text").Label("Confirmed for"),
				infolists.TextEntry("reviewed").Label("Checked"),
				infolists.TextEntry("reviewed_by").Label("Checked by"),
				infolists.TextEntry("reason").Label("Why rejected"),
			),
			infolists.Section("Receipts").Schema(
				infolists.TextEntry("files").Label("Files"),
				infolists.RepeatableEntry("photos").Columns(2).Schema(
					infolists.ImageEntry("photo"),
					infolists.TextEntry("name").Label("File"),
				),
			),
		)
	})
	res.OnList(func(ctx *filament.Context, search, _, _ string, page, perPage int, filters map[string]string) ([]*ProofRow, int, error) {
		return listProofs(ctx, m, proofs.Query{Status: proofs.Status(filters["status"]), Search: search,
			Limit: perPage, Offset: pageOffset(page, perPage)})
	})
	res.OnFind(func(ctx *filament.Context, id string) (*ProofRow, error) {
		p, err := m.Proof(saas.InvoiceContext(ctx.GoContext()), id)
		if err != nil {
			return nil, fmt.Errorf("record not found")
		}
		return proofRow(m, p), nil
	})
	return res
}

// markWaiting fills in what customers reported on the invoices and staff have
// not decided yet.
func markWaiting(ctx context.Context, b *saas.Billing, rows ...*InvoiceRow) error {
	ids := make([]string, len(rows))
	for i, r := range rows {
		ids[i] = r.ID
	}
	waiting, err := b.WaitingPayments(ctx, ids...)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if w := waiting[r.ID]; w.Count > 0 {
			r.Waiting, r.WaitingText = w.Count, payment.FormatMoney(w.Amount, r.Currency)
		}
	}
	return nil
}
