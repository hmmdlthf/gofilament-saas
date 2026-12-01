package partners

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golaravel/gofilament-saas/saas"
)

// Changing partner (modelled on Microsoft CSP partner transfers):
//
//  1. Request: the customer chooses to go direct (or to another partner),
//     the new partner asks to take the customer over, or staff move it.
//  2. Consent: the customer must accept a partner's request; its own
//     requests and staff moves are consented already. The old partner is
//     told and can raise a dispute for staff (unpaid invoices, say) but
//     can't block the move.
//  3. Effective date: the next renewal, or at once when staff allow it
//     (Settings.AllowImmediateTransfers, or a staff move marked immediate):
//     a partner-billed period is then split, the old partner credited for
//     what is left and the new one charged for it.
//  4. On the effective date the old partner-of-record period ends and a new
//     one starts, so commissions and margin move with it; the subscription
//     is billed to the new partner from its next renewal (or to the
//     customer); the old partner's delegated access ends. Invoices already
//     issued stay with whoever issued them.

// Who asks for a transfer.
const (
	ByCustomer = "customer"
	ByPartner  = "partner"
	ByStaff    = "staff"
)

// TransferRequest asks for a change of partner.
type TransferRequest struct {
	// TenantID, or Email (the customer's billing email), names the
	// customer.
	TenantID string
	Email    string
	// ToPartnerID is the new partner; "" moves the customer to direct
	// billing.
	ToPartnerID string
	// ByKind is ByCustomer, ByPartner (the new partner) or ByStaff; By is
	// the user.
	ByKind string
	By     string
	// Immediate asks for the move to happen at once (staff, or with
	// Settings.AllowImmediateTransfers).
	Immediate bool
	Note      string
}

func (t *Transfer) log(at time.Time, by, text string) {
	t.Log = append(t.Log, LogLine{At: at, By: by, Text: text})
}

// RequestTransfer starts a change of partner.
func (m *Manager) RequestTransfer(ctx context.Context, req TransferRequest) (*Transfer, error) {
	tenant := req.TenantID
	if tenant == "" && req.Email != "" && m.billing != nil {
		email := strings.ToLower(strings.TrimSpace(req.Email))
		list, _, err := m.billing.Customers(ctx, saas.CustomerQuery{Search: email})
		if err != nil {
			return nil, err
		}
		for _, c := range list {
			if strings.EqualFold(c.Email, email) {
				tenant = c.TenantID
			}
		}
	}
	if tenant == "" {
		return nil, fmt.Errorf("%w: no customer with that tenant or email", ErrInvalid)
	}
	from := ""
	if a, err := m.AttributionFor(ctx, tenant); err == nil {
		from = a.PartnerID
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if from == req.ToPartnerID {
		return nil, fmt.Errorf("%w: the customer is already there", ErrInvalid)
	}
	if req.ToPartnerID != "" {
		to, err := m.Partner(ctx, req.ToPartnerID)
		if err != nil {
			return nil, err
		}
		if to.Kind != Reseller {
			return nil, fmt.Errorf("%w: customers move to resellers (agents get theirs by referral)", ErrInvalid)
		}
		if ok, why := m.CanEarn(ctx, to); !ok {
			return nil, fmt.Errorf("%w: %s", ErrStatus, why)
		}
	}
	set, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if req.Immediate && req.ByKind != ByStaff && !set.AllowImmediateTransfers {
		return nil, fmt.Errorf("%w: transfers take effect at the next renewal", ErrInvalid)
	}
	now := m.now()
	t := &Transfer{ID: newID("trf"), TenantID: tenant, FromPartnerID: from, ToPartnerID: req.ToPartnerID, Status: TransferRequested,
		RequestedBy: req.ByKind, Requester: req.By, Immediate: req.Immediate, Note: strings.TrimSpace(req.Note), CreatedAt: now}
	if c, err := m.billing.CustomerByTenant(ctx, tenant); err == nil {
		t.CustomerLabel = c.Name
	}
	switch req.ByKind {
	case ByPartner:
		if req.ToPartnerID == "" {
			return nil, fmt.Errorf("%w: a partner asks to take a customer over", ErrInvalid)
		}
	case ByCustomer, ByStaff:
		t.Status, t.ConsentBy, t.ConsentAt = TransferScheduled, req.By, now
		t.EffectiveAt = m.effectiveAt(ctx, t)
	default:
		return nil, fmt.Errorf("%w: requested by %q", ErrInvalid, req.ByKind)
	}
	t.log(now, req.By, "Requested by the "+req.ByKind)
	if err := m.create(ctx, t); err != nil {
		if errors.Is(err, ErrDuplicate) {
			return nil, fmt.Errorf("%w: a change of partner is already under way for this customer", ErrDuplicate)
		}
		return nil, err
	}
	m.dispatch(EventTransferRequested, Event{Transfer: t})
	if t.Status == TransferScheduled {
		m.dispatch(EventTransferScheduled, Event{Transfer: t})
		if !t.EffectiveAt.After(m.now()) {
			return m.completeTransfer(ctx, t.ID)
		}
	}
	return t, nil
}

// effectiveAt is when a consented transfer happens: now when immediate or
// without a live subscription, else at the end of the current period.
func (m *Manager) effectiveAt(ctx context.Context, t *Transfer) time.Time {
	now := m.now()
	if t.Immediate || m.billing == nil {
		return now
	}
	if s, err := m.billing.LiveSubscription(ctx, t.TenantID); err == nil && s.CurrentPeriodEnd.After(now) {
		return s.CurrentPeriodEnd
	}
	return now
}

// Transfer returns a transfer.
func (m *Manager) Transfer(ctx context.Context, id string) (*Transfer, error) {
	return get[Transfer](ctx, m.store, kindTransfer, id)
}

// TransferQuery filters Transfers.
type TransferQuery struct {
	TenantID string
	// PartnerID lists transfers from or to the partner.
	PartnerID string
	Status    TransferStatus
	Open      bool
	Page      int
	PerPage   int
}

// Transfers lists transfers, newest first.
func (m *Manager) Transfers(ctx context.Context, q TransferQuery) ([]*Transfer, int, error) {
	f := Filter{K1: q.TenantID, K2: string(q.Status)}
	if q.Open {
		f.K2In = []string{string(TransferRequested), string(TransferScheduled), string(TransferDisputed)}
	}
	if q.PartnerID == "" {
		f.Page, f.PerPage = q.Page, q.PerPage
		return find[Transfer](ctx, m.store, kindTransfer, f)
	}
	from := f
	from.K3 = "from:" + q.PartnerID
	to := f
	to.K4 = "to:" + q.PartnerID
	a, _, err := find[Transfer](ctx, m.store, kindTransfer, from)
	if err != nil {
		return nil, 0, err
	}
	b, _, err := find[Transfer](ctx, m.store, kindTransfer, to)
	if err != nil {
		return nil, 0, err
	}
	all := append(a, b...)
	for i := 1; i < len(all); i++ { // newest first
		for j := i; j > 0 && all[j].CreatedAt.After(all[j-1].CreatedAt); j-- {
			all[j], all[j-1] = all[j-1], all[j]
		}
	}
	n := len(all)
	if q.PerPage > 0 {
		from := (max(q.Page, 1) - 1) * q.PerPage
		if from >= n {
			return nil, n, nil
		}
		all = all[from:min(from+q.PerPage, n)]
	}
	return all, n, nil
}

func (m *Manager) moveTransfer(ctx context.Context, id, by, text string, fn func(t *Transfer) error) (*Transfer, error) {
	return change[Transfer](ctx, m, kindTransfer, id, func(t *Transfer) error {
		if err := fn(t); err != nil {
			return err
		}
		t.log(m.now(), by, text)
		return nil
	})
}

// AcceptTransfer records the customer's consent to a partner's request.
func (m *Manager) AcceptTransfer(ctx context.Context, id, tenantID, by string) (*Transfer, error) {
	t, err := m.moveTransfer(ctx, id, by, "Accepted by the customer", func(t *Transfer) error {
		if t.TenantID != tenantID {
			return ErrNotFound
		}
		if t.Status != TransferRequested {
			return fmt.Errorf("%w: the transfer is %s", ErrStatus, t.Status)
		}
		t.Status, t.ConsentBy, t.ConsentAt = TransferScheduled, by, m.now()
		t.EffectiveAt = m.effectiveAt(ctx, t)
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.dispatch(EventTransferScheduled, Event{Transfer: t})
	if !t.EffectiveAt.After(m.now()) {
		return m.completeTransfer(ctx, t.ID)
	}
	return t, nil
}

// DeclineTransfer records the customer saying no.
func (m *Manager) DeclineTransfer(ctx context.Context, id, tenantID, by string) (*Transfer, error) {
	t, err := m.moveTransfer(ctx, id, by, "Declined by the customer", func(t *Transfer) error {
		if t.TenantID != tenantID {
			return ErrNotFound
		}
		if t.Status != TransferRequested {
			return fmt.Errorf("%w: the transfer is %s", ErrStatus, t.Status)
		}
		t.Status = TransferDeclined
		return nil
	})
	if err == nil {
		m.dispatch(EventTransferDeclined, Event{Transfer: t})
	}
	return t, err
}

// CancelTransfer withdraws a transfer that hasn't happened. by is the user;
// partnerID, when set, must be the partner that asked.
func (m *Manager) CancelTransfer(ctx context.Context, id, partnerID, by string) (*Transfer, error) {
	t, err := m.moveTransfer(ctx, id, by, "Canceled", func(t *Transfer) error {
		if partnerID != "" && (t.RequestedBy != ByPartner || t.ToPartnerID != partnerID) {
			return ErrNotFound
		}
		if !t.Open() {
			return fmt.Errorf("%w: the transfer is %s", ErrStatus, t.Status)
		}
		t.Status = TransferCanceled
		return nil
	})
	if err == nil {
		m.dispatch(EventTransferCanceled, Event{Transfer: t})
	}
	return t, err
}

// DisputeTransfer is the old partner objecting (unpaid invoices, a
// contract): the transfer waits for staff.
func (m *Manager) DisputeTransfer(ctx context.Context, id, fromPartnerID, reason, by string) (*Transfer, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, fmt.Errorf("%w: give a reason", ErrInvalid)
	}
	t, err := m.moveTransfer(ctx, id, by, "Disputed: "+reason, func(t *Transfer) error {
		if t.FromPartnerID == "" || t.FromPartnerID != fromPartnerID {
			return ErrNotFound
		}
		if t.Status != TransferRequested && t.Status != TransferScheduled {
			return fmt.Errorf("%w: the transfer is %s", ErrStatus, t.Status)
		}
		t.Status, t.Dispute, t.DisputedAt = TransferDisputed, reason, m.now()
		return nil
	})
	if err == nil {
		m.dispatch(EventTransferDisputed, Event{Transfer: t, Reason: reason})
	}
	return t, err
}

// ResolveDispute is staff deciding a dispute: allowed, the transfer goes on
// (waiting for consent if it had none); refused, it is declined.
func (m *Manager) ResolveDispute(ctx context.Context, id string, allow bool, note, by string) (*Transfer, error) {
	text := "Dispute refused: the transfer is declined"
	if allow {
		text = "Dispute resolved: the transfer goes ahead"
	}
	if note != "" {
		text += " (" + note + ")"
	}
	t, err := m.moveTransfer(ctx, id, by, text, func(t *Transfer) error {
		if t.Status != TransferDisputed {
			return fmt.Errorf("%w: the transfer is %s", ErrStatus, t.Status)
		}
		t.Resolution = note
		switch {
		case !allow:
			t.Status = TransferDeclined
		case t.ConsentAt.IsZero():
			t.Status = TransferRequested
		default:
			t.Status = TransferScheduled
			if t.EffectiveAt.Before(m.now()) {
				t.EffectiveAt = m.now()
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !allow {
		m.dispatch(EventTransferDeclined, Event{Transfer: t, Reason: note})
		return t, nil
	}
	if t.Status == TransferScheduled && !t.EffectiveAt.After(m.now()) {
		return m.completeTransfer(ctx, t.ID)
	}
	return t, nil
}

// MakeImmediate has staff move a transfer to now.
func (m *Manager) MakeImmediate(ctx context.Context, id, by string) (*Transfer, error) {
	t, err := m.moveTransfer(ctx, id, by, "Made immediate", func(t *Transfer) error {
		if !t.Open() {
			return fmt.Errorf("%w: the transfer is %s", ErrStatus, t.Status)
		}
		t.Immediate = true
		if t.Status == TransferScheduled {
			t.EffectiveAt = m.now()
		}
		return nil
	})
	if err != nil || t.Status != TransferScheduled {
		return t, err
	}
	return m.completeTransfer(ctx, t.ID)
}

// TransferAll moves every customer of a partner (leaving the program) to
// another partner or, with toPartnerID "", to direct billing. Customers
// with a transfer under way are skipped. It returns how many it moved or
// scheduled.
func (m *Manager) TransferAll(ctx context.Context, fromPartnerID, toPartnerID string, immediate bool, by string) (int, error) {
	attrs, _, err := m.Attributions(ctx, AttributionQuery{PartnerID: fromPartnerID, Live: true})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, a := range attrs {
		if _, err := m.RequestTransfer(ctx, TransferRequest{TenantID: a.TenantID, ToPartnerID: toPartnerID, ByKind: ByStaff, By: by,
			Immediate: immediate, Note: "partner leaving"}); err != nil {
			if errors.Is(err, ErrDuplicate) {
				continue
			}
			return n, err
		}
		n++
	}
	return n, nil
}

// completeDue completes scheduled transfers whose date came.
func (m *Manager) completeDue(ctx context.Context) (int, error) {
	list, _, err := find[Transfer](ctx, m.store, kindTransfer, Filter{K2: string(TransferScheduled), DueBy: m.now(), Oldest: true})
	if err != nil {
		return 0, err
	}
	n := 0
	for _, t := range list {
		if _, err := m.completeTransfer(ctx, t.ID); err != nil {
			m.log.Error("partners: transfer", "transfer", t.ID, "error", err)
			continue
		}
		n++
	}
	return n, nil
}

// completeTransfer makes a scheduled transfer happen. Each step is safe to
// repeat, so a run that stopped half way is finished by the next.
func (m *Manager) completeTransfer(ctx context.Context, id string) (*Transfer, error) {
	t, err := m.Transfer(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Status != TransferScheduled {
		return t, nil
	}
	now := m.now()
	var to *Partner
	if t.ToPartnerID != "" {
		if to, err = m.Partner(ctx, t.ToPartnerID); err != nil {
			return nil, err
		}
	}
	toName := "direct billing"
	if to != nil {
		toName = to.Kind.Label() + " " + to.Name
	}
	// 1. the partner-of-record period
	if cur, err := m.AttributionFor(ctx, t.TenantID); err == nil && cur.PartnerID != t.ToPartnerID {
		if _, err := m.EndAttribution(ctx, cur.ID, "moved to "+toName); err != nil && !errors.Is(err, ErrStatus) {
			return nil, err
		}
	} else if err != nil && !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if to != nil {
		if cur, err := m.AttributionFor(ctx, t.TenantID); errors.Is(err, ErrNotFound) {
			a := &Attribution{ID: newID("attr"), TenantID: t.TenantID, PartnerID: to.ID, PartnerKind: to.Kind, Source: SourceTransfer,
				StartedAt: now, CustomerLabel: payPick(t.CustomerLabel, mask(t.TenantID)), CreatedAt: now}
			if err := m.create(ctx, a); err != nil && !errors.Is(err, ErrDuplicate) {
				return nil, err
			}
			m.dispatch(EventAttributed, Event{Partner: to, Attribution: a, Reason: "transfer"})
		} else if err != nil {
			return nil, err
		} else if cur.PartnerID != to.ID {
			return nil, fmt.Errorf("%w: the customer is now with another partner", ErrConflict)
		}
	}
	// 2. billing
	if m.billing != nil {
		if s, err := m.billing.LiveSubscription(ctx, t.TenantID); err == nil {
			if err := m.transferBilling(ctx, t, s, to); err != nil {
				return nil, err
			}
		}
	}
	// 3. the old partner's delegated access
	if t.FromPartnerID != "" {
		if err := m.endAllAccess(ctx, t.FromPartnerID, t.TenantID, "the customer changed partner"); err != nil {
			return nil, err
		}
	}
	t, err = m.moveTransfer(ctx, t.ID, "", "Completed", func(t *Transfer) error {
		if t.Status != TransferScheduled {
			return fmt.Errorf("%w: the transfer is %s", ErrStatus, t.Status)
		}
		t.Status, t.CompletedAt = TransferCompleted, now
		return nil
	})
	if err != nil {
		return nil, err
	}
	m.dispatch(EventTransferCompleted, Event{Transfer: t, Partner: to})
	if to != nil {
		_, _ = m.Refresh(ctx, to.ID)
	}
	return t, nil
}

// transferBilling moves who pays for the subscription. A partner-billed
// period moved at once is split: the old partner is credited for what is
// left of it, and the new one (if it pays too) charged for it.
func (m *Manager) transferBilling(ctx context.Context, t *Transfer, s *saas.Subscription, to *Partner) error {
	billedTo := ""
	if to != nil && to.Mode() == PartnerBills && s.Collection != saas.CollectGateway {
		billedTo = to.ID
	}
	now := m.now()
	if t.Immediate && now.Before(s.CurrentPeriodEnd) && s.Status != saas.Trialing {
		price, err := m.billing.Price(ctx, s.PriceID)
		if err != nil {
			return err
		}
		whole := s.CurrentPeriodEnd.Sub(s.CurrentPeriodStart).Milliseconds()
		left := s.CurrentPeriodEnd.Sub(now).Milliseconds()
		ref := "transfer:" + t.ID
		if s.BilledTo != "" {
			if old, err := m.Partner(ctx, s.BilledTo); err == nil {
				if err := m.chargeChain(ctx, old, s, price, s.Quantity, now, s.CurrentPeriodEnd, "proration", ref+":credit", -left, whole,
					"Customer moved: unused time on "+m.planLabel(ctx, s, price, s.Quantity)); err != nil {
					return err
				}
			}
		}
		if billedTo != "" && s.BilledTo != "" {
			// the customer's period was paid by a partner: the new one takes over the rest
			if err := m.chargeChain(ctx, to, s, price, s.Quantity, now, s.CurrentPeriodEnd, "proration", ref+":charge", left, whole,
				"Customer moved in: rest of "+m.planLabel(ctx, s, price, s.Quantity)); err != nil {
				return err
			}
		}
	}
	if s.BilledTo != billedTo {
		if _, err := m.billing.SetBilledTo(ctx, s.ID, billedTo); err != nil {
			return err
		}
	}
	return nil
}
