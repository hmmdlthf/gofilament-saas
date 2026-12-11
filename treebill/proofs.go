package treebill

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/storage"
)

const kindProof = "tree_proof"

// Events of the proof flow; their payload is a ProofEvent.
const (
	EventProofSubmitted = "treebill.proof_submitted"
	EventProofAccepted  = "treebill.proof_accepted"
	EventProofRejected  = "treebill.proof_rejected"
)

// Proof statuses.
const (
	ProofPending  = "pending"
	ProofAccepted = "accepted"
	ProofRejected = "rejected"
)

// MaxProofSize is the largest proof file, in bytes.
const MaxProofSize = 10 << 20

// Proof errors.
var (
	ErrProofTooLarge = fmt.Errorf("%w: a proof file is at most 10 MB", ErrInvalid)
	ErrProofType     = fmt.Errorf("%w: a proof file is a PDF, PNG or JPEG", ErrInvalid)
)

// Proof is a payer's proof of a bank transfer for one invoice.
type Proof struct {
	ID, InvoiceID, IssuerID, PayerID, Filename, Path, Reference, Status, Reason, SubmittedBy, ReviewedBy string
	ContentType                                                                                          string // as sniffed from the file
	Amount                                                                                               int64
	SubmittedAt                                                                                          time.Time
	ReviewedAt                                                                                           *time.Time
	Version                                                                                              int
}

func (p *Proof) setVersion(v int) { p.Version = v }

// ProofEvent is the payload of the proof events.
type ProofEvent struct{ Proof *Proof }

// ProofQuery filters Proofs. Empty fields match anything; Limit 0 is no limit.
type ProofQuery struct {
	InvoiceID, IssuerID, PayerID, Status string
	Offset, Limit                        int
}

func (p *Proof) doc(version int, created time.Time) partners.Doc {
	body, _ := json.Marshal(p)
	return partners.Doc{Kind: kindProof, ID: p.ID, Version: version, K1: p.InvoiceID, K2: p.PayerID, K3: p.IssuerID, K4: p.Status,
		Search: strings.ToLower(p.Reference + " " + p.Filename), CreatedAt: created, Body: body}
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// proofName makes a file name safe to keep: no directories, only
// [A-Za-z0-9._-], at most 100 characters (the extension is kept).
func proofName(name string) string {
	name = name[strings.LastIndexAny(name, `/\`)+1:]
	name = unsafeName.ReplaceAllString(name, "_")
	if len(name) > 100 {
		ext := path.Ext(name)
		if len(ext) > 10 {
			ext = ""
		}
		name = name[:100-len(ext)] + ext
	}
	if strings.Trim(name, "._") == "" {
		return "proof"
	}
	return name
}

// proofType is the type of a proof file by its bytes: "application/pdf",
// "image/png" or "image/jpeg", or "".
func proofType(data []byte) string {
	head := data[:min(len(data), 512)]
	switch t := http.DetectContentType(head); t {
	case "application/pdf", "image/png", "image/jpeg":
		return t
	}
	return ""
}

func (b *Billing) proofDisk() (storage.Driver, error) {
	d := storage.Disk(b.files)
	if d == nil {
		return nil, fmt.Errorf("treebill: storage disk %q is not configured", b.files)
	}
	return d, nil
}

// SubmitProof stores a payer's proof of a bank transfer for one of its open
// invoices, awaiting review. amount is what was paid; 0 means all that is
// due. The file is checked by its bytes: a PDF, PNG or JPEG of at most 10 MB.
func (b *Billing) SubmitProof(ctx context.Context, invoiceID, payer string, file io.Reader, filename, contentType string, size, amount int64, reference, by string) (*Proof, error) {
	if size > MaxProofSize {
		return nil, ErrProofTooLarge
	}
	inv, err := b.invoices.Invoice(ctx, invoiceID)
	if err != nil {
		if errors.Is(err, invoice.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if !strings.HasPrefix(inv.IssuerID, issuerPrefix) || inv.Customer.ID != payer || payer == "" {
		return nil, ErrNotFound
	}
	if inv.Status != invoice.Open {
		return nil, invalid("a proof needs an open invoice; this one is %s", inv.Status)
	}
	if amount <= 0 {
		amount = inv.AmountDue
	}
	if amount > inv.AmountDue {
		return nil, invalid("the proof is for %d but %d is due", amount, inv.AmountDue)
	}
	if contentType != "" {
		mt, _, _ := mime.ParseMediaType(contentType)
		if mt != "application/octet-stream" && !declaredOK(mt) {
			return nil, ErrProofType
		}
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxProofSize+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxProofSize {
		return nil, ErrProofTooLarge
	}
	if len(data) == 0 {
		return nil, invalid("the proof file is empty")
	}
	ct := proofType(data)
	if ct == "" {
		return nil, ErrProofType
	}
	disk, err := b.proofDisk()
	if err != nil {
		return nil, err
	}

	issuer := strings.TrimPrefix(inv.IssuerID, issuerPrefix)
	p := &Proof{ID: invoice.NewID("prf"), InvoiceID: inv.ID, IssuerID: issuer, PayerID: payer, Filename: proofName(filename),
		Reference: strings.TrimSpace(reference), Status: ProofPending, SubmittedBy: by, ContentType: ct, Amount: amount, SubmittedAt: b.now()}
	p.Path = fmt.Sprintf("tree-proofs/%s/%s-%s", inv.ID, p.ID, p.Filename)
	if err := disk.PutReader(p.Path, bytes.NewReader(data)); err != nil {
		return nil, fmt.Errorf("treebill: storing the proof: %w", err)
	}
	d := p.doc(0, p.SubmittedAt)
	if err := b.store.Create(ctx, &d); err != nil {
		_ = disk.Delete(p.Path)
		return nil, err
	}
	b.dispatch(EventProofSubmitted, ProofEvent{Proof: p})
	b.settleStanding(ctx, payer)
	return p, nil
}

func declaredOK(mt string) bool {
	return mt == "application/pdf" || mt == "image/png" || mt == "image/jpeg"
}

// settleStanding refreshes a payer's stored standing; a failure is logged,
// since the next RunDue repeats it.
func (b *Billing) settleStanding(ctx context.Context, payer string) {
	if err := b.refreshStanding(ctx, payer); err != nil {
		b.log.Error("treebill: standing refresh failed", "payer", payer, "err", err)
	}
}

func (b *Billing) loadProof(ctx context.Context, id string) (*Proof, *partners.Doc, error) {
	var p Proof
	d, err := b.get(ctx, kindProof, id, &p)
	if err != nil {
		return nil, nil, err
	}
	p.Version = d.Version
	return &p, d, nil
}

// review moves a pending proof to its new state.
func (b *Billing) review(ctx context.Context, p *Proof, cur *partners.Doc, status, by string) error {
	now := b.now()
	p.Status, p.ReviewedBy, p.ReviewedAt = status, by, &now
	d := p.doc(cur.Version, cur.CreatedAt)
	if err := b.store.Update(ctx, &d); err != nil {
		return err
	}
	p.Version = d.Version
	return nil
}

// AcceptProof accepts a pending proof and records a "bank_transfer" payment
// on its invoice, with the Ref "proof:<id>". amount <= 0 means the proof's
// own amount. Only a pending proof can be accepted, so accepting twice
// records one payment.
func (b *Billing) AcceptProof(ctx context.Context, proofID string, amount int64, by string) (*Proof, error) {
	p, cur, err := b.loadProof(ctx, proofID)
	if err != nil {
		return nil, err
	}
	if p.Status != ProofPending {
		return nil, invalid("the proof is %s, not pending", p.Status)
	}
	if amount <= 0 {
		amount = p.Amount
	}
	ref := "proof:" + p.ID
	cur0, err := b.invoices.Invoice(ctx, p.InvoiceID)
	if err != nil {
		return nil, err
	}
	if !slices.ContainsFunc(cur0.Payments, func(pr invoice.PaymentRecord) bool { return pr.Ref == ref }) && amount > cur0.AmountDue {
		return nil, invalid("%d is more than the %d due", amount, cur0.AmountDue)
	}
	// The payment is recorded by Ref, so a crash before the proof is saved
	// is repaired by accepting again.
	inv, err := b.invoices.RecordPayment(ctx, p.InvoiceID, invoice.PaymentRecord{Ref: ref, Amount: amount,
		Method: "bank_transfer", At: b.now(), Note: "Proof of transfer accepted by " + by})
	if err != nil {
		if errors.Is(err, invoice.ErrOverpaid) {
			return nil, invalid("%v", err)
		}
		return nil, err
	}
	for _, pr := range inv.Payments { // the first recording wins on a retry
		if pr.Ref == ref {
			amount = pr.Amount
		}
	}
	p.Amount = amount
	if err := b.review(ctx, p, cur, ProofAccepted, by); err != nil {
		return nil, err
	}
	b.dispatch(EventProofAccepted, ProofEvent{Proof: p})
	b.settleStanding(ctx, p.PayerID)
	return p, nil
}

// RejectProof rejects a pending proof; the reason is required and shown to the payer.
func (b *Billing) RejectProof(ctx context.Context, proofID, reason, by string) (*Proof, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return nil, invalid("rejecting a proof needs a reason")
	}
	p, cur, err := b.loadProof(ctx, proofID)
	if err != nil {
		return nil, err
	}
	if p.Status != ProofPending {
		return nil, invalid("the proof is %s, not pending", p.Status)
	}
	p.Reason = reason
	if err := b.review(ctx, p, cur, ProofRejected, by); err != nil {
		return nil, err
	}
	b.dispatch(EventProofRejected, ProofEvent{Proof: p})
	b.settleStanding(ctx, p.PayerID)
	return p, nil
}

// Proofs lists proofs, newest first, and the number that match.
func (b *Billing) Proofs(ctx context.Context, q ProofQuery) ([]*Proof, int, error) {
	return list[Proof](ctx, b, kindProof, partners.Filter{K1: q.InvoiceID, K2: q.PayerID, K3: q.IssuerID, K4: q.Status}, nil, q.Offset, q.Limit)
}

// OpenProof returns the proof's file and its content type. The caller closes the reader.
func (b *Billing) OpenProof(ctx context.Context, proofID string) (io.ReadCloser, string, error) {
	p, _, err := b.loadProof(ctx, proofID)
	if err != nil {
		return nil, "", err
	}
	disk, err := b.proofDisk()
	if err != nil {
		return nil, "", err
	}
	r, err := disk.GetStream(p.Path)
	if err != nil {
		return nil, "", fmt.Errorf("treebill: opening the proof: %w", err)
	}
	return r, p.ContentType, nil
}
