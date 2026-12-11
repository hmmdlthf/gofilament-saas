package treebill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/golaravel/pkg/events"
	"github.com/golaravel/golaravel/pkg/invoice"
)

// Doc kinds.
const (
	kindProfile   = "tree_profile"
	kindAgreement = "tree_agreement"
	kindCharge    = "tree_charge"
)

// Options configure Billing.
type Options struct {
	Store    partners.Store // its own instance, e.g. partners.NewSQLStore(db, d, "billing_tree_")
	Invoices *invoice.Manager
	Tree     Tree
	Meter    Meter
	// Events receives billing events; nil means the global dispatcher.
	Events *events.Dispatcher
	// Files is the golaravel storage disk payment proofs are kept on; default "public".
	Files string
	// BeforeFinalize runs on each draft invoice before it is finalized; an
	// error leaves the draft. nil: none.
	BeforeFinalize func(ctx context.Context, inv *invoice.Invoice) error
	Now            func() time.Time // nil = time.Now
	Logger         *slog.Logger
}

// Billing lets accounts bill the accounts directly below them.
type Billing struct {
	store          partners.Store
	invoices       *invoice.Manager
	tree           Tree
	meter          Meter
	dispatch       func(name string, payload any)
	files          string
	beforeFinalize func(ctx context.Context, inv *invoice.Invoice) error
	now            func() time.Time
	log            *slog.Logger
}

// New returns a Billing. Store, Invoices and Tree are required.
func New(o Options) (*Billing, error) {
	if o.Store == nil || o.Invoices == nil || o.Tree == nil {
		return nil, fmt.Errorf("%w: Store, Invoices and Tree are required", ErrInvalid)
	}
	b := &Billing{store: o.Store, invoices: o.Invoices, tree: o.Tree, meter: o.Meter, files: o.Files,
		beforeFinalize: o.BeforeFinalize, now: o.Now, log: o.Logger}
	if b.files == "" {
		b.files = "public"
	}
	if b.now == nil {
		b.now = time.Now
	}
	if b.log == nil {
		b.log = slog.Default()
	}
	if d := o.Events; d != nil {
		b.dispatch = func(n string, p any) { _ = d.Dispatch(n, p) }
	} else {
		b.dispatch = func(n string, p any) { _ = events.Dispatch(n, p) }
	}
	return b, nil
}

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrInvalid}, a...)...)
}

// today is the current date in loc.
func (b *Billing) today(loc *time.Location) Date { return DateOf(b.now().In(loc)) }

// decode reads a doc's JSON body into v.
func decode(d *partners.Doc, v any) error {
	if err := json.Unmarshal(d.Body, v); err != nil {
		return fmt.Errorf("treebill: corrupt %s %s: %w", d.Kind, d.ID, err)
	}
	return nil
}

func (b *Billing) get(ctx context.Context, kind, id string, v any) (*partners.Doc, error) {
	d, err := b.store.Get(ctx, kind, id)
	if err != nil {
		if errors.Is(err, partners.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return d, decode(d, v)
}

// list finds docs of a kind and decodes them into *T; filter, when set,
// drops docs after the store's own filtering. offset and limit page the
// result; the count is of all matches.
func list[T any](ctx context.Context, b *Billing, kind string, f partners.Filter, keep func(*T) bool, offset, limit int) ([]*T, int, error) {
	docs, _, err := b.store.Find(ctx, kind, f)
	if err != nil {
		return nil, 0, err
	}
	var out []*T
	for _, d := range docs {
		v := new(T)
		if err := decode(d, v); err != nil {
			return nil, 0, err
		}
		if s, ok := any(v).(interface{ setVersion(int) }); ok {
			s.setVersion(d.Version)
		}
		if keep == nil || keep(v) {
			out = append(out, v)
		}
	}
	n := len(out)
	offset = max(offset, 0)
	if offset >= n {
		return nil, n, nil
	}
	out = out[offset:]
	if limit > 0 && limit < len(out) {
		out = out[:limit]
	}
	return out, n, nil
}

// requireParent checks that issuer is payer's direct parent.
func (b *Billing) requireParent(ctx context.Context, issuer, payer string) error {
	if issuer == "" || payer == "" || issuer == payer {
		return invalid("an issuer and a different payer are required")
	}
	p, ok, err := b.tree.Parent(ctx, payer)
	if err != nil {
		return err
	}
	if !ok || p != issuer {
		return ErrNotParent
	}
	return nil
}
