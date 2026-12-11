package treebill

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/partners"
	"github.com/golaravel/golaravel/pkg/invoice"
)

const kindStanding = "tree_standing"

// EventStandingChanged fires when a payer's own level changes; its payload is a StandingEvent.
const EventStandingChanged = "treebill.standing_changed"

// Level is how far behind a payer is, from ok to suspended (ordered).
type Level string

// Levels.
const (
	LevelOK        Level = "ok"
	LevelWarning   Level = "warning"
	LevelBlocked   Level = "blocked"
	LevelSuspended Level = "suspended"
)

func (l Level) rank() int {
	switch l {
	case LevelWarning:
		return 1
	case LevelBlocked:
		return 2
	case LevelSuspended:
		return 3
	}
	return 0
}

// Cascades reports whether the level reaches the payer's whole subtree.
func (l Level) Cascades() bool { return l.rank() >= LevelBlocked.rank() }

// Standing is where a tenant stands with the account that bills it.
type Standing struct {
	TenantID string
	Level    Level
	// Cause is the tenant whose own standing sets Level (itself or an ancestor).
	Cause             string
	InvoiceID, Number string // the invoice behind the level
	DaysOverdue       int
	Since             time.Time // when the level was reached
}

// StandingEvent is the payload of EventStandingChanged.
type StandingEvent struct {
	TenantID string
	From, To Level
	Standing Standing
}

// invoiceRelevant reports whether inv counts toward standing: an open
// invoice issued by treebill.
func invoiceRelevant(inv *invoice.Invoice) bool {
	return inv.Kind != invoice.KindCreditNote && inv.Status == invoice.Open && strings.HasPrefix(inv.IssuerID, issuerPrefix)
}

const issuerPrefix = "iss_tree_"

// Standing is tenant's own standing as a payer: the level of its worst open
// invoice issued through treebill. An invoice with a proof awaiting review
// counts as at most a warning when the pending proofs on it cover its amount due.
func (b *Billing) Standing(ctx context.Context, tenant string) (Standing, error) {
	st := Standing{TenantID: tenant, Level: LevelOK, Cause: tenant}
	invs, _, err := b.invoices.Invoices(ctx, invoice.Query{CustomerID: tenant, Status: invoice.Open})
	if err != nil {
		return st, err
	}
	var pending map[string]int64
	profiles := map[string]*Profile{}
	for _, inv := range invs {
		if !invoiceRelevant(inv) {
			continue
		}
		issuer := strings.TrimPrefix(inv.IssuerID, issuerPrefix)
		p, ok := profiles[issuer]
		if !ok {
			if p, err = b.Profile(ctx, issuer); errors.Is(err, ErrNoProfile) {
				b.log.Warn("treebill: issuer has no profile; standing uses the default rules and UTC", "issuer", issuer)
				p = &Profile{TenantID: issuer, TimeZone: "UTC", Rules: Rules{WarnDays: 1, BlockDays: 14, SuspendDays: 30}}
			} else if err != nil {
				return st, err
			}
			profiles[issuer] = p
		}
		loc := p.location()
		due := inv.DueAt
		if due.IsZero() {
			due = inv.IssuedAt
		}
		days := b.today(loc).Sub(DateOf(due.In(loc)))
		level, threshold := levelFor(p.Rules, days)
		if level == LevelOK {
			continue
		}
		if level.rank() > LevelWarning.rank() {
			if pending == nil {
				if pending, err = b.pendingInvoices(ctx, tenant); err != nil {
					return st, err
				}
			}
			if pending[inv.ID] >= inv.AmountDue { // proofs that cover what is due
				level, threshold = LevelWarning, p.Rules.WarnDays
			}
		}
		if level.rank() > st.Level.rank() || (level == st.Level && days > st.DaysOverdue) {
			st = Standing{TenantID: tenant, Level: level, Cause: tenant, InvoiceID: inv.ID, Number: inv.Number, DaysOverdue: days,
				Since: DateOf(due.In(loc)).AddDays(threshold).In(loc)}
		}
	}
	return st, nil
}

// levelFor is the level of an invoice days past its due date, and the days
// at which that level starts. Any level above ok needs at least one day.
func levelFor(r Rules, days int) (Level, int) {
	switch {
	case days < 1:
		return LevelOK, 0
	case days >= r.SuspendDays:
		return LevelSuspended, r.SuspendDays
	case days >= r.BlockDays:
		return LevelBlocked, r.BlockDays
	case days >= r.WarnDays:
		return LevelWarning, r.WarnDays
	}
	return LevelOK, 0
}

// pendingInvoices is, per invoice of payer, the sum of its proofs awaiting review.
func (b *Billing) pendingInvoices(ctx context.Context, payer string) (map[string]int64, error) {
	docs, _, err := b.store.Find(ctx, kindProof, partners.Filter{K2: payer, K4: ProofPending})
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, d := range docs {
		var p Proof
		if err := decode(d, &p); err != nil {
			return nil, err
		}
		out[d.K1] += p.Amount
	}
	return out, nil
}

// EffectiveStanding is the worst of tenant's own level and the levels of
// its ancestors that are blocked or suspended: a warning stays with the
// account that has it. Cause names the account whose standing sets the level.
func (b *Billing) EffectiveStanding(ctx context.Context, tenant string) (Standing, error) {
	eff, err := b.Standing(ctx, tenant)
	if err != nil {
		return eff, err
	}
	anc, err := b.tree.Ancestors(ctx, tenant)
	if err != nil {
		return eff, err
	}
	for _, a := range anc { // nearest first: on a tie the nearest stays the cause
		s, err := b.Standing(ctx, a)
		if err != nil {
			return eff, err
		}
		if s.Level.Cascades() && s.Level.rank() > eff.Level.rank() {
			eff = s
		}
	}
	eff.TenantID = tenant
	return eff, nil
}

// refreshStanding re-evaluates payer's own standing, stores it, and fires
// EventStandingChanged when the level changed.
func (b *Billing) refreshStanding(ctx context.Context, payer string) error {
	st, err := b.Standing(ctx, payer)
	if err != nil {
		return err
	}
	var prev Standing
	cur, err := b.store.Get(ctx, kindStanding, payer)
	switch {
	case errors.Is(err, partners.ErrNotFound):
		cur, prev.Level = nil, LevelOK
	case err != nil:
		return err
	default:
		if err := decode(cur, &prev); err != nil {
			return err
		}
	}
	if prev.Level == st.Level {
		return nil
	}
	body, _ := json.Marshal(st)
	d := partners.Doc{Kind: kindStanding, ID: payer, K1: payer, K2: string(st.Level), CreatedAt: b.now(), Body: body}
	if cur == nil {
		err = b.store.Create(ctx, &d)
	} else {
		d.Version, d.CreatedAt = cur.Version, cur.CreatedAt
		err = b.store.Update(ctx, &d)
	}
	if err != nil {
		return err
	}
	b.dispatch(EventStandingChanged, StandingEvent{TenantID: payer, From: prev.Level, To: st.Level, Standing: st})
	return nil
}

// runStandings re-evaluates every payer with open treebill invoices and
// every payer whose stored standing is not ok (so one that is paid up
// returns to ok).
func (b *Billing) runStandings(ctx context.Context, res *RunResult) {
	payers := map[string]bool{}
	invs, _, err := b.invoices.Invoices(ctx, invoice.Query{Status: invoice.Open})
	if err != nil {
		res.fail(fmt.Errorf("treebill: standing: %w", err))
		return
	}
	for _, inv := range invs {
		if invoiceRelevant(inv) && inv.Customer.ID != "" {
			payers[inv.Customer.ID] = true
		}
	}
	docs, _, err := b.store.Find(ctx, kindStanding, partners.Filter{K2In: []string{string(LevelWarning), string(LevelBlocked), string(LevelSuspended)}})
	if err != nil {
		res.fail(fmt.Errorf("treebill: standing: %w", err))
		return
	}
	for _, d := range docs {
		payers[d.ID] = true
	}
	ids := make([]string, 0, len(payers))
	for id := range payers {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if err := b.refreshStanding(ctx, id); err != nil {
			res.fail(fmt.Errorf("treebill: standing of %s: %w", id, err))
		}
	}
}
