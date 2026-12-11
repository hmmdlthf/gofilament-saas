package treebill

import (
	"context"
	"fmt"

	"github.com/golaravel/gofilament-saas/partners"
)

// Activation refusal reasons.
const (
	ReasonStanding  = "standing"
	ReasonBlockFull = "block_full"
)

// ActivationError says why a unit cannot be activated.
type ActivationError struct {
	Reason  string // "standing" or "block_full"
	Account string // the account whose standing or block refuses
	// Units and Active are, for block_full, the block's units and the units active under it.
	Units, Active int
	Standing      *Standing // for standing
}

func (e *ActivationError) Error() string {
	if e.Reason == ReasonBlockFull {
		return fmt.Sprintf("treebill: account %s has its block of %d units full (%d active)", e.Account, e.Units, e.Active)
	}
	level := Level("")
	if e.Standing != nil {
		level = e.Standing.Level
	}
	return fmt.Sprintf("treebill: account %s is %s for non-payment", e.Account, level)
}

// CanActivate checks whether tenant may activate add more units: its
// effective standing must not be blocked or suspended (which covers every
// ancestor), and no unit block with overage "block" up the tree may be
// exceeded. The tenant's own blocks are checked first, then its
// ancestors', nearest first. It returns nil or an *ActivationError.
func (b *Billing) CanActivate(ctx context.Context, tenant string, add int) error {
	eff, err := b.EffectiveStanding(ctx, tenant)
	if err != nil {
		return err
	}
	if eff.Level.Cascades() {
		return &ActivationError{Reason: ReasonStanding, Account: eff.Cause, Standing: &eff}
	}
	anc, err := b.tree.Ancestors(ctx, tenant)
	if err != nil {
		return err
	}
	for _, acct := range append([]string{tenant}, anc...) {
		if err := b.checkBlocks(ctx, acct, add); err != nil {
			return err
		}
	}
	return nil
}

// checkBlocks refuses when acct is the payer of a block-overage unit block
// that add more active units would exceed.
func (b *Billing) checkBlocks(ctx context.Context, acct string, add int) error {
	ags, _, err := list[Agreement](ctx, b, kindAgreement, partners.Filter{K2: acct, K3: StatusActive}, nil, 0, 0)
	if err != nil {
		return err
	}
	active, counted := 0, false
	for _, a := range ags {
		if a.Kind != KindUnitBlock || a.Overage != OverageBlock {
			continue
		}
		loc, err := b.issuerLocation(ctx, a.IssuerID)
		if err != nil {
			return err
		}
		today := b.today(loc)
		if today.Before(a.Start) || (a.End != nil && !today.Before(*a.End)) {
			continue
		}
		if b.meter == nil {
			return invalid("no Meter is configured, and %s has a block that refuses overage", label(a))
		}
		if !counted {
			if active, err = b.meter.ActiveUnits(ctx, acct); err != nil {
				return err
			}
			counted = true
		}
		if units := a.unitsOn(today); active+add > units {
			return &ActivationError{Reason: ReasonBlockFull, Account: acct, Units: units, Active: active}
		}
	}
	return nil
}
