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

// CanMove checks whether n active units may move from account from to
// account to. The standing check is CanActivate's, on to, except that a
// standing caused by from or one of from's ancestors does not refuse: the
// units are already under that account. A block counts
// only where the units are new: to and those of its ancestors that are
// neither from nor one of from's ancestors, since the others already hold
// the units. An empty from is CanActivate. It returns nil or an
// *ActivationError.
func (b *Billing) CanMove(ctx context.Context, from, to string, n int) error {
	if from == "" {
		return b.CanActivate(ctx, to, n)
	}
	fromAnc, err := b.tree.Ancestors(ctx, from)
	if err != nil {
		return err
	}
	held := map[string]bool{from: true}
	for _, a := range fromAnc {
		held[a] = true
	}
	eff, err := b.EffectiveStanding(ctx, to)
	if err != nil {
		return err
	}
	// A unit moving inside the account that is blocked (or below it) is
	// already under that account: not a new activation.
	if eff.Level.Cascades() && !held[eff.Cause] {
		return &ActivationError{Reason: ReasonStanding, Account: eff.Cause, Standing: &eff}
	}
	toAnc, err := b.tree.Ancestors(ctx, to)
	if err != nil {
		return err
	}
	for _, acct := range append([]string{to}, toAnc...) {
		if held[acct] {
			continue
		}
		if err := b.checkBlocks(ctx, acct, n); err != nil {
			return err
		}
	}
	return nil
}
