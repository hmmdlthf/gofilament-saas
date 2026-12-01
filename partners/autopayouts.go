package partners

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/golaravel/golaravel/pkg/ledger"
	"github.com/golaravel/golaravel/pkg/payment"
)

// Automated partner payouts, through golaravel's payout drivers (Stripe
// Connect, PayPal Payouts, manual transfers):
//
//   - Onboarding: a partner sets up a payout account on a payout gateway
//     (SetUpPayoutAccount); Stripe finishes it on its own pages
//     (PayoutOnboardingLink). The account's status (from the gateway's
//     webhooks) completes the payout_account onboarding step.
//   - Batches: staff create draft batches (CreatePayoutBatches), one per
//     gateway, of every partner whose payable balance reached its threshold
//     and whose account is active; review them, then send them
//     (SendPayoutBatch) — or cancel them.
//   - Ledger: a batched amount moves from the partner's payable balance to
//     "in transit" at once, so it is never paid twice; payout events then
//     settle it: paid → out to cash, failed or canceled → back to payable,
//     returned (after being paid) → back to payable.

// InTransitAccount is a partner's account of payouts on their way.
func InTransitAccount(partnerID string) string { return "partner:" + partnerID + ":in_transit" }

// Payout states in the ledger.
const (
	payoutReserved = "reserved"
	payoutReleased = "released"
	payoutPaid     = "paid"
	payoutReturned = "returned"
)

// PayoutGateways lists the platform's gateways that can pay out.
func (m *Manager) PayoutGateways(ctx context.Context) ([]*payment.GatewayConfig, error) {
	if m.payments == nil {
		return nil, nil
	}
	all, err := m.payments.GatewayConfigs(payment.ForPlatform(ctx))
	if err != nil {
		return nil, err
	}
	var out []*payment.GatewayConfig
	for _, g := range all {
		if d, ok := m.payments.Registry().Driver(g.Driver); ok && d.Features.Payouts && g.Enabled {
			out = append(out, g)
		}
	}
	return out, nil
}

// PayoutFields are the details a gateway needs from a partner (bank
// details for manual transfers, an email for PayPal; none for Stripe).
func (m *Manager) PayoutFields(ctx context.Context, gatewayID string) ([]payment.Field, error) {
	gs, err := m.PayoutGateways(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range gs {
		if g.ID == gatewayID {
			d, _ := m.payments.Registry().Driver(g.Driver)
			return d.PayoutFields, nil
		}
	}
	return nil, fmt.Errorf("%w: %q doesn't pay out", ErrInvalid, gatewayID)
}

// SetUpPayoutAccount opens a payout account for a partner on a payout
// gateway and links it (replacing an earlier one). details fill the
// driver's PayoutFields.
func (m *Manager) SetUpPayoutAccount(ctx context.Context, partnerID, gatewayID, currency string, details map[string]string, by string) (*payment.PayoutAccount, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if !p.Status.Live() {
		return nil, fmt.Errorf("%w: the partner is %s", ErrStatus, p.Status)
	}
	if _, err := m.PayoutFields(ctx, gatewayID); err != nil {
		return nil, err
	}
	a, err := m.payments.CreatePayoutAccount(payment.ForPlatform(ctx), gatewayID, payment.PayoutAccountRequest{
		Recipient: payment.Recipient{OwnerType: "partner", OwnerID: p.ID, Name: p.Name, Email: p.Email, Country: p.Country,
			Currency: strings.ToUpper(currency)},
		Details: details})
	if err != nil {
		return nil, err
	}
	if _, err := m.SetPayoutAccount(ctx, p.ID, a.ID, by); err != nil {
		return nil, err
	}
	return a, nil
}

// PayoutAccountOf returns a partner's payout account (masked).
func (m *Manager) PayoutAccountOf(ctx context.Context, partnerID string) (*payment.PayoutAccount, error) {
	p, err := m.Partner(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if p.PayoutAccountID == "" || m.payments == nil {
		return nil, ErrNotFound
	}
	return m.payments.PayoutAccount(payment.ForPlatform(ctx), p.PayoutAccountID)
}

// PayoutOnboardingLink is where the partner finishes its payout account at
// the gateway (Stripe's onboarding), returning to returnURL.
func (m *Manager) PayoutOnboardingLink(ctx context.Context, partnerID, returnURL string) (string, error) {
	a, err := m.PayoutAccountOf(ctx, partnerID)
	if err != nil {
		return "", err
	}
	return m.payments.PayoutOnboardingLink(payment.ForPlatform(ctx), a.ID, payPick(returnURL, m.baseURL, "/"))
}

// SyncPayoutAccount asks the gateway for the account's status now.
func (m *Manager) SyncPayoutAccount(ctx context.Context, partnerID string) (*payment.PayoutAccount, error) {
	a, err := m.PayoutAccountOf(ctx, partnerID)
	if err != nil {
		return nil, err
	}
	if a, err = m.payments.SyncPayoutAccount(payment.ForPlatform(ctx), a.ID); err != nil {
		return nil, err
	}
	_, err = m.Refresh(ctx, partnerID)
	return a, err
}

// onPayoutAccount refreshes the partner whose account changed (its
// onboarding step).
func (m *Manager) onPayoutAccount(ctx context.Context, a *payment.PayoutAccount) error {
	if a.Recipient.OwnerType != "partner" || a.Recipient.OwnerID == "" {
		return nil
	}
	p, err := m.Partner(ctx, a.Recipient.OwnerID)
	if err != nil || p.PayoutAccountID != a.ID {
		return nil
	}
	if _, err := m.Refresh(ctx, p.ID); err != nil {
		return err
	}
	if a.Status == payment.AccountActive {
		m.dispatch(EventPayoutAccountReady, Event{Partner: p})
	}
	return nil
}

// ---- batches ---------------------------------------------------------------------------

// BatchResult is a batch created by CreatePayoutBatches.
type BatchResult struct {
	Batch *payment.PayoutBatch
	// Payouts are the partner payouts in it.
	Payouts []*Payout
}

// SkippedPayout is a partner owed money that couldn't be batched.
type SkippedPayout struct {
	Partner  *Partner
	Currency string
	Amount   int64
	Reason   string
}

// CreatePayoutBatches makes draft batches, one per payout gateway, of every
// partner owed at least its program's threshold whose payout account is
// active. The amounts move to "in transit" at once. Staff review the drafts
// and send them with SendPayoutBatch.
func (m *Manager) CreatePayoutBatches(ctx context.Context, note, by string) ([]BatchResult, []SkippedPayout, error) {
	if m.payments == nil {
		return nil, nil, fmt.Errorf("%w: no payments manager", ErrDisabled)
	}
	due, err := m.DuePayouts(ctx)
	if err != nil {
		return nil, nil, err
	}
	type item struct {
		p   *Partner
		a   *payment.PayoutAccount
		cur string
		amt int64
	}
	byGateway := map[string][]item{}
	var skipped []SkippedPayout
	for _, d := range due {
		skip := func(why string) {
			skipped = append(skipped, SkippedPayout{Partner: d.Partner, Currency: d.Currency, Amount: d.Amount, Reason: why})
		}
		if !d.Ready {
			skip(payPick(d.Reason, "the payout account is not ready"))
			continue
		}
		a, err := m.PayoutAccountOf(ctx, d.Partner.ID)
		if err != nil {
			skip("no payout account: record a manual payout instead")
			continue
		}
		if a.Status != payment.AccountActive {
			skip("the payout account is " + string(a.Status))
			continue
		}
		byGateway[a.GatewayID] = append(byGateway[a.GatewayID], item{d.Partner, a, d.Currency, d.Amount})
	}
	gws := make([]string, 0, len(byGateway))
	for g := range byGateway {
		gws = append(gws, g)
	}
	sort.Strings(gws)
	run := strconv.FormatInt(m.now().UnixNano(), 36)
	var out []BatchResult
	for _, gw := range gws {
		items := byGateway[gw]
		reqs := make([]payment.PayoutRequest, 0, len(items))
		for _, it := range items {
			reqs = append(reqs, payment.PayoutRequest{AccountID: it.a.ID, Amount: it.amt, Currency: it.cur,
				Key: "partner:" + it.p.ID + ":" + it.cur + ":" + run, Reference: "Partner earnings", Description: "Payout to " + it.p.Name,
				Metadata: map[string]string{"partner": it.p.ID}})
		}
		b, err := m.payments.CreatePayoutBatch(payment.ForPlatform(ctx), gw, reqs, note, by)
		if err != nil {
			return out, skipped, err
		}
		_, list, err := m.payments.PayoutBatchSummary(payment.ForPlatform(ctx), b.ID)
		if err != nil {
			return out, skipped, err
		}
		res := BatchResult{Batch: b}
		for _, po := range list {
			pp, err := m.trackPayout(ctx, po, by)
			if err != nil {
				return out, skipped, err
			}
			res.Payouts = append(res.Payouts, pp)
		}
		out = append(out, res)
	}
	return out, skipped, nil
}

// trackPayout records a sent payout and reserves its amount.
func (m *Manager) trackPayout(ctx context.Context, po *payment.Payout, by string) (*Payout, error) {
	pid := po.Metadata["partner"]
	if list, _, err := find[Payout](ctx, m.store, kindPayout, Filter{K3: po.ID, PerPage: 1}); err == nil && len(list) > 0 {
		return m.syncPayout(ctx, list[0].ID, po)
	} else if err != nil {
		return nil, err
	}
	pp := &Payout{ID: newID("po"), PartnerID: pid, Amount: po.Amount, Currency: po.Currency, Method: po.Driver, Reference: po.Reference,
		By: by, PaymentPayoutID: po.ID, BatchID: po.BatchID, GatewayID: po.GatewayID, Status: string(po.Status), CreatedAt: m.now()}
	if err := m.create(ctx, pp); err != nil {
		return nil, err
	}
	return m.syncPayout(ctx, pp.ID, po)
}

// syncPayout follows a payout's status into its record and the ledger.
func (m *Manager) syncPayout(ctx context.Context, id string, po *payment.Payout) (*Payout, error) {
	var from string
	pp, err := change[Payout](ctx, m, kindPayout, id, func(pp *Payout) error {
		from = pp.Status
		want := pp.State
		switch po.Status {
		case payment.PayoutPending, payment.PayoutProcessing:
			if pp.State == "" || pp.State == payoutReleased {
				want = payoutReserved
			}
		case payment.PayoutPaid:
			want = payoutPaid
		case payment.PayoutFailed, payment.PayoutCanceled:
			if pp.State == payoutReserved || pp.State == "" {
				want = payoutReleased
			}
		case payment.PayoutReturned:
			want = payoutReturned
		}
		pp.Status, pp.Failure = string(po.Status), po.FailureReason
		if po.Status == payment.PayoutPaid && pp.PaidAt.IsZero() {
			pp.PaidAt = payTime(po.PaidAt, m.now())
		}
		// one ledger move per state change; the key makes a retried save
		// post it once
		for _, step := range payoutSteps(pp.State, want) {
			if err := m.postPayoutStep(ctx, pp, pp.Seq+1, step); err != nil {
				return err
			}
			pp.Seq++
			pp.State = step[1]
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if from != pp.Status {
		p, _ := m.Partner(ctx, pp.PartnerID)
		m.dispatch(EventPayoutUpdated, Event{Partner: p, Payout: pp})
	}
	return pp, nil
}

// payoutSteps are the ledger moves from one state to another: a payout paid
// straight from "released" (a retry) is reserved first.
func payoutSteps(from, to string) [][2]string {
	if from == to || to == "" {
		return nil
	}
	switch {
	case from == "" && to == payoutReleased:
		return nil // never reserved
	case (from == "" || from == payoutReleased) && to == payoutPaid:
		return [][2]string{{from, payoutReserved}, {payoutReserved, payoutPaid}}
	case (from == "" || from == payoutReleased) && to == payoutReturned:
		return nil // never paid
	case from == payoutReserved && to == payoutReturned:
		return [][2]string{{from, payoutPaid}, {payoutPaid, payoutReturned}}
	case from == payoutPaid && to != payoutReturned:
		return nil // only a return undoes a paid payout
	case from == payoutReturned:
		return nil
	}
	return [][2]string{{from, to}}
}

func (m *Manager) postPayoutStep(ctx context.Context, pp *Payout, seq int, step [2]string) error {
	payable, err := m.account(ctx, PayableAccount(pp.PartnerID), "Earnings owed: "+pp.PartnerID, ledger.Liability)
	if err != nil {
		return err
	}
	transit, err := m.account(ctx, InTransitAccount(pp.PartnerID), "Payouts in transit: "+pp.PartnerID, ledger.Liability)
	if err != nil {
		return err
	}
	cash, err := m.account(ctx, AccountPayoutCash, "Partner payouts", ledger.Asset)
	if err != nil {
		return err
	}
	var debit, credit *ledger.Account
	var desc string
	switch step[1] {
	case payoutReserved:
		debit, credit, desc = payable, transit, "Payout on its way"
	case payoutReleased:
		debit, credit, desc = transit, payable, "Payout failed: back in the balance"
	case payoutPaid:
		debit, credit, desc = transit, cash, "Payout"
	case payoutReturned:
		debit, credit, desc = cash, payable, "Payout returned: back in the balance"
	default:
		return nil
	}
	_, err = m.ledger.Post(lctx(ctx), ledger.Transaction{Key: "payout:" + pp.ID + ":" + strconv.Itoa(seq), Description: desc,
		Ref: "payout:" + pp.ID, Meta: map[string]string{"partner": pp.PartnerID, "payout": pp.PaymentPayoutID},
		Entries: []ledger.Entry{ledger.Debit(debit.ID, pp.Amount, pp.Currency), ledger.Credit(credit.ID, pp.Amount, pp.Currency)}})
	return err
}

// onPayoutEvent follows a golaravel payout of a partner.
func (m *Manager) onPayoutEvent(ctx context.Context, po *payment.Payout) error {
	if po.Metadata["partner"] == "" {
		return nil
	}
	list, _, err := find[Payout](ctx, m.store, kindPayout, Filter{K3: po.ID, PerPage: 1})
	if err != nil {
		return err
	}
	if len(list) == 0 {
		// a payout sent outside CreatePayoutBatches (staff in the payments
		// screens): track it too
		_, err = m.trackPayout(ctx, po, payPick(po.ApprovedBy, "payments"))
		return err
	}
	_, err = m.syncPayout(ctx, list[0].ID, po)
	return err
}

// SendPayoutBatch approves and sends a draft batch.
func (m *Manager) SendPayoutBatch(ctx context.Context, batchID, by string) (*payment.PayoutBatch, error) {
	if strings.TrimSpace(by) == "" {
		return nil, fmt.Errorf("%w: say who approves the batch", ErrInvalid)
	}
	return m.payments.SendPayoutBatch(payment.ForPlatform(ctx), batchID, by)
}

// CancelPayoutBatch cancels a draft batch; its amounts go back to the
// partners' balances.
func (m *Manager) CancelPayoutBatch(ctx context.Context, batchID, by string) (*payment.PayoutBatch, error) {
	return m.payments.CancelPayoutBatch(payment.ForPlatform(ctx), batchID, by)
}

// PayoutBatches lists the platform's payout batches with partner payouts.
func (m *Manager) PayoutBatches(ctx context.Context, page, perPage int) ([]*payment.PayoutBatch, int, error) {
	return m.payments.PayoutBatches(payment.ForPlatform(ctx), payment.PayoutBatchQuery{Page: page, PerPage: perPage})
}

// BatchPayouts lists the partner payouts of a batch.
func (m *Manager) BatchPayouts(ctx context.Context, batchID string) ([]*Payout, error) {
	out, _, err := find[Payout](ctx, m.store, kindPayout, Filter{K4: batchID, Oldest: true})
	return out, err
}

// InTransit is what a partner has on its way per currency.
func (m *Manager) InTransit(ctx context.Context, partnerID string) (map[string]int64, error) {
	out := map[string]int64{}
	a, err := m.ledger.AccountByCode(lctx(ctx), InTransitAccount(partnerID))
	if errors.Is(err, ledger.ErrNotFound) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	bals, err := m.ledger.Balances(lctx(ctx), a.ID)
	for _, b := range bals {
		if b.Normal != 0 {
			out[b.Currency] = b.Normal
		}
	}
	return out, err
}
