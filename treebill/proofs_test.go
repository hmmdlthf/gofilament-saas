package treebill_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/golaravel/gofilament-saas/treebill"
	"github.com/golaravel/golaravel/pkg/invoice"
	"github.com/golaravel/golaravel/pkg/storage"
)

var (
	pdfBytes  = []byte("%PDF-1.4\n1 0 obj\n<<>>\nendobj\n")
	pngBytes  = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00")
	jpegBytes = []byte("\xff\xd8\xff\xe0\x00\x10JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")
	htmlBytes = []byte("<!DOCTYPE html><html><body>hi</body></html>")
)

func bytesReader(b []byte) io.Reader { return bytes.NewReader(b) }

func (e *stEnv) openInvoice(t *testing.T) *invoice.Invoice {
	t.Helper()
	return e.owe(t, "1", "2", d(2026, 12, 11))
}

func TestSubmitProof(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.openInvoice(t)
	disk := storage.Disk("treebill-test-" + t.Name())

	big := make([]byte, 10<<20+1)
	copy(big, pdfBytes)
	if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytes.NewReader(big), "big.pdf", "application/pdf", int64(len(big)), 0, "", "u"); !errors.Is(err, treebill.ErrProofTooLarge) {
		t.Errorf("10MB+1 = %v", err)
	}
	// a lying size does not help
	if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytes.NewReader(big), "big.pdf", "application/pdf", 10, 0, "", "u"); !errors.Is(err, treebill.ErrProofTooLarge) {
		t.Errorf("understated size = %v", err)
	}
	exact := make([]byte, 10<<20)
	copy(exact, pdfBytes)
	if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytes.NewReader(exact), "x.pdf", "application/pdf", int64(len(exact)), 0, "", "u"); err != nil {
		t.Errorf("exactly 10MB = %v", err)
	}
	if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(htmlBytes), "a.html", "text/html", 0, 0, "", "u"); !errors.Is(err, treebill.ErrProofType) {
		t.Errorf("declared html = %v", err)
	}
	// declared as a PDF, but the bytes are HTML
	if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(htmlBytes), "a.pdf", "application/pdf", 0, 0, "", "u"); !errors.Is(err, treebill.ErrProofType) {
		t.Errorf("sniffed html = %v", err)
	}
	if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(nil), "a.pdf", "application/pdf", 0, 0, "", "u"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("empty = %v", err)
	}
	for _, c := range []struct {
		data []byte
		name string
		ct   string
	}{{pdfBytes, "a.pdf", "application/pdf"}, {pngBytes, "a.png", "image/png"}, {jpegBytes, "a.jpg", "image/jpeg"}, {pngBytes, "noct.png", ""}} {
		if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(c.data), c.name, c.ct, int64(len(c.data)), 0, "", "u"); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	if _, err := e.b.SubmitProof(ctx, inv.ID, "3", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 0, "", "u"); !errors.Is(err, treebill.ErrNotFound) {
		t.Errorf("another payer = %v", err)
	}
	if _, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, inv.AmountDue+1, "", "u"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("more than due = %v", err)
	}

	p, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pngBytes), "../my receipt (1).png", "image/png", 0, 5000, " ref-1 ", "user-2")
	if err != nil {
		t.Fatal(err)
	}
	if want := "tree-proofs/" + inv.ID + "/" + p.ID + "-my_receipt__1_.png"; p.Path != want {
		t.Errorf("path = %q, want %q", p.Path, want)
	}
	if p.Status != "pending" || p.IssuerID != "1" || p.PayerID != "2" || p.Amount != 5000 || p.Reference != "ref-1" || p.SubmittedBy != "user-2" || p.ContentType != "image/png" {
		t.Errorf("proof = %+v", p)
	}
	if got, err := disk.Get(p.Path); err != nil || !bytes.Equal(got, pngBytes) {
		t.Errorf("stored = %v %v", got, err)
	}
	r, ct, err := e.b.OpenProof(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, _ := io.ReadAll(r); !bytes.Equal(got, pngBytes) || ct != "image/png" {
		t.Errorf("open = %q %q", got, ct)
	}
	// amount 0 means all that is due
	if q, _ := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "a.pdf", "", 0, 0, "", "u"); q == nil || q.Amount != inv.AmountDue {
		t.Errorf("default amount = %+v", q)
	}
	list, n, err := e.b.Proofs(ctx, treebill.ProofQuery{InvoiceID: inv.ID, PayerID: "2", Status: "pending"})
	if err != nil || n != len(list) || n < 6 {
		t.Errorf("proofs = %d %v", n, err)
	}
}

func TestSubmitProofRefusesPaidAndVoid(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	paid := e.openInvoice(t)
	e.pay(t, paid.ID)
	if _, err := e.b.SubmitProof(ctx, paid.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 0, "", "u"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("paid = %v", err)
	}
	void := e.openInvoice(t)
	if _, err := e.inv.Void(ctx, void.ID, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.SubmitProof(ctx, void.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 0, "", "u"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("void = %v", err)
	}
	if _, err := e.b.SubmitProof(ctx, "nope", "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 0, "", "u"); !errors.Is(err, treebill.ErrNotFound) {
		t.Errorf("unknown = %v", err)
	}
}

func TestSubmitProofSanitizesAndCapsName(t *testing.T) {
	e := newStEnv(t)
	inv := e.openInvoice(t)
	long := strings.Repeat("a", 300) + ".pdf"
	p, err := e.b.SubmitProof(context.Background(), inv.ID, "2", bytesReader(pdfBytes), long, "application/pdf", 0, 0, "", "u")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Filename) != 100 || !strings.HasSuffix(p.Filename, ".pdf") {
		t.Errorf("filename = %d %q", len(p.Filename), p.Filename)
	}
	for _, name := range []string{"", "..", "ü€.pdf"} {
		q, err := e.b.SubmitProof(context.Background(), inv.ID, "2", bytesReader(pdfBytes), name, "", 0, 0, "", "u")
		if err != nil || strings.ContainsAny(q.Filename, "/\\ ") || q.Filename == "" || q.Filename == ".." {
			t.Errorf("%q -> %q %v", name, q.Filename, err)
		}
	}
}

func TestAcceptProofRecordsPayment(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.openInvoice(t)
	p, err := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 4000, "", "u")
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.b.AcceptProof(ctx, p.ID, 0, "rev-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != "accepted" || got.ReviewedBy != "rev-1" || got.ReviewedAt == nil || got.Amount != 4000 {
		t.Errorf("proof = %+v", got)
	}
	cur, _ := e.inv.Invoice(ctx, inv.ID)
	if len(cur.Payments) != 1 || cur.Payments[0].Method != "bank_transfer" || cur.Payments[0].Ref != "proof:"+p.ID ||
		cur.Payments[0].Amount != 4000 || !strings.Contains(cur.Payments[0].Note, "rev-1") || cur.AmountDue != inv.AmountDue-4000 {
		t.Errorf("payments = %+v due %d", cur.Payments, cur.AmountDue)
	}
	if _, err := e.b.AcceptProof(ctx, p.ID, 0, "rev-1"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("second accept = %v", err)
	}
	if _, err := e.b.RejectProof(ctx, p.ID, "late", "rev-1"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("reject after accept = %v", err)
	}
	cur, _ = e.inv.Invoice(ctx, inv.ID)
	if len(cur.Payments) != 1 {
		t.Errorf("payments = %d", len(cur.Payments))
	}

	// an explicit amount overrides the proof's
	q, _ := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "b.pdf", "application/pdf", 0, 100, "", "u")
	if got, err := e.b.AcceptProof(ctx, q.ID, 250, "rev-2"); err != nil || got.Amount != 250 {
		t.Errorf("explicit amount = %+v %v", got, err)
	}
	cur, _ = e.inv.Invoice(ctx, inv.ID)
	if len(cur.Payments) != 2 || cur.Payments[1].Amount != 250 {
		t.Errorf("payments = %+v", cur.Payments)
	}
	if _, err := e.b.AcceptProof(ctx, "nope", 0, "r"); !errors.Is(err, treebill.ErrNotFound) {
		t.Errorf("unknown = %v", err)
	}
}

func TestAcceptProofRepairsAfterPartialFailure(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.openInvoice(t)
	p, _ := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 4000, "", "u")
	// the payment was recorded, but the proof was not updated
	if _, err := e.inv.RecordPayment(ctx, inv.ID, invoice.PaymentRecord{Ref: "proof:" + p.ID, Amount: 4000, Method: "bank_transfer"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.AcceptProof(ctx, p.ID, 0, "rev"); err != nil {
		t.Fatal(err)
	}
	cur, _ := e.inv.Invoice(ctx, inv.ID)
	if len(cur.Payments) != 1 {
		t.Errorf("payments = %d", len(cur.Payments))
	}
}

func TestAcceptProofClearsStanding(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.owe(t, "1", "2", d(2026, 11, 1))
	e.setNow(2026, 12, 11)
	p, _ := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 0, "", "u")
	if _, err := e.b.AcceptProof(ctx, p.ID, 0, "rev"); err != nil {
		t.Fatal(err)
	}
	if s := e.level(t, "2"); s.Level != treebill.LevelOK {
		t.Errorf("standing = %+v", s)
	}
}

func TestRejectProofNeedsReason(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.openInvoice(t)
	p, _ := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 0, "", "u")
	for _, reason := range []string{"", "  "} {
		if _, err := e.b.RejectProof(ctx, p.ID, reason, "rev"); !errors.Is(err, treebill.ErrInvalid) {
			t.Errorf("reason %q = %v", reason, err)
		}
	}
	got, err := e.b.RejectProof(ctx, p.ID, "wrong amount", "rev")
	if err != nil || got.Status != "rejected" || got.Reason != "wrong amount" || got.ReviewedBy != "rev" || got.ReviewedAt == nil {
		t.Fatalf("got = %+v %v", got, err)
	}
	if _, err := e.b.RejectProof(ctx, p.ID, "again", "rev"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("second reject = %v", err)
	}
	if _, err := e.b.AcceptProof(ctx, p.ID, 0, "rev"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("accept after reject = %v", err)
	}
	if cur, _ := e.inv.Invoice(ctx, inv.ID); len(cur.Payments) != 0 {
		t.Errorf("payments = %+v", cur.Payments)
	}
}

func TestEventsFired(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.owe(t, "1", "2", d(2026, 12, 1))
	e.setNow(2026, 12, 20) // blocked
	if _, err := e.b.RunDue(ctx); err != nil {
		t.Fatal(err)
	}
	if n := len(e.fired[treebill.EventStandingChanged]); n != 1 {
		t.Fatalf("standing events = %d", n)
	}
	p1, _ := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 0, "", "u")
	p2, _ := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "b.pdf", "application/pdf", 0, 0, "", "u")
	if _, err := e.b.RejectProof(ctx, p1.ID, "no", "r"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.b.AcceptProof(ctx, p2.ID, 0, "r"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{treebill.EventProofSubmitted, treebill.EventProofRejected, treebill.EventProofAccepted} {
		want := 1
		if name == treebill.EventProofSubmitted {
			want = 2
		}
		if n := len(e.fired[name]); n != want {
			t.Errorf("%s fired %d, want %d", name, n, want)
		}
	}
	if pe := e.fired[treebill.EventProofAccepted][0].(treebill.ProofEvent); pe.Proof.ID != p2.ID {
		t.Errorf("payload = %+v", pe)
	}
	// blocked -> warning (pending proof) -> blocked (rejected, p2 still pending: warning) -> ok (accepted)
	last := e.fired[treebill.EventStandingChanged]
	if se := last[len(last)-1].(treebill.StandingEvent); se.To != treebill.LevelOK {
		t.Errorf("last standing event = %+v", se)
	}
}

func TestAcceptProofOverDueIsInvalid(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.openInvoice(t)
	p, _ := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 100, "", "u")
	if _, err := e.b.AcceptProof(ctx, p.ID, inv.AmountDue+1, "rev"); !errors.Is(err, treebill.ErrInvalid) {
		t.Errorf("err = %v", err)
	}
	if got, _, _ := e.b.Proofs(ctx, treebill.ProofQuery{Status: "pending"}); len(got) != 1 {
		t.Errorf("proof must stay pending")
	}
}

func TestAcceptProofRetryKeepsRecordedAmount(t *testing.T) {
	e := newStEnv(t)
	ctx := context.Background()
	inv := e.openInvoice(t)
	p, _ := e.b.SubmitProof(ctx, inv.ID, "2", bytesReader(pdfBytes), "a.pdf", "application/pdf", 0, 4000, "", "u")
	if _, err := e.inv.RecordPayment(ctx, inv.ID, invoice.PaymentRecord{Ref: "proof:" + p.ID, Amount: 4000, Method: "bank_transfer"}); err != nil {
		t.Fatal(err)
	}
	got, err := e.b.AcceptProof(ctx, p.ID, 7000, "rev")
	if err != nil || got.Amount != 4000 {
		t.Errorf("got = %+v %v", got, err)
	}
}
