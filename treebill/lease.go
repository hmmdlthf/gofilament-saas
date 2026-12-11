package treebill

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/golaravel/pkg/invoice"
)

// The run lease: one doc that RunDue holds while it works, so two processes
// never run at once. A holder that dies keeps it until it expires.
const (
	kindLease = "tree_lease"
	runLease  = "run_due"
	leaseTTL  = 30 * time.Minute
)

type leaseBody struct {
	Owner   string    `json:"owner"`
	Expires time.Time `json:"expires"` // zero: released
}

func leaseDoc(l leaseBody, version int, created time.Time) partners.Doc {
	body, _ := json.Marshal(l)
	return partners.Doc{Kind: kindLease, ID: runLease, Uniq: runLease, Version: version, CreatedAt: created, Body: body}
}

// takeLease takes the run lease for a new owner. ok is false when another
// owner holds it and it has not expired. Creating the doc and updating it
// at its version are both atomic, so only one taker wins.
func (b *Billing) takeLease(ctx context.Context) (owner string, ok bool, err error) {
	now := b.now()
	owner = invoice.NewID("run")
	mine := leaseBody{Owner: owner, Expires: now.Add(leaseTTL)}
	d := leaseDoc(mine, 0, now)
	if err := b.store.Create(ctx, &d); err == nil {
		return owner, true, nil
	} else if !errors.Is(err, partners.ErrDuplicate) {
		return "", false, err
	}
	cur, err := b.store.Get(ctx, kindLease, runLease)
	if err != nil {
		return "", false, err
	}
	var held leaseBody
	if err := decode(cur, &held); err != nil {
		return "", false, err
	}
	if !held.Expires.IsZero() && now.Before(held.Expires) {
		return "", false, nil
	}
	if !held.Expires.IsZero() {
		b.log.WarnContext(ctx, "treebill: taking over an expired run lease", "holder", held.Owner, "expired", held.Expires)
	}
	d = leaseDoc(mine, cur.Version, cur.CreatedAt)
	if err := b.store.Update(ctx, &d); err != nil {
		if errors.Is(err, partners.ErrConflict) {
			return "", false, nil // another run took it first
		}
		return "", false, err
	}
	return owner, true, nil
}

// releaseLease releases the lease if owner still holds it.
func (b *Billing) releaseLease(ctx context.Context, owner string) error {
	cur, err := b.store.Get(ctx, kindLease, runLease)
	if err != nil {
		return err
	}
	var held leaseBody
	if err := decode(cur, &held); err != nil {
		return err
	}
	if held.Owner != owner {
		return nil // expired and taken over
	}
	d := leaseDoc(leaseBody{Owner: owner}, cur.Version, cur.CreatedAt)
	if err := b.store.Update(ctx, &d); err != nil && !errors.Is(err, partners.ErrConflict) {
		return err
	}
	return nil
}
