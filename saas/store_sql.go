package saas

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/database"
)

// SQLStore keeps billing in six tables (saas_plans, saas_addons, saas_offers,
// saas_prices, saas_customers, saas_subscriptions with the given prefix) on SQLite, MySQL
// or Postgres. Searchable fields are columns; the record is a JSON body.
type SQLStore struct {
	db                                        *sql.DB
	d                                         database.Dialect
	plans, addons, offers, prices, cust, subs string
}

// NewSQLStore returns the store; call Migrate before use.
func NewSQLStore(db *sql.DB, dialect database.Dialect, prefix ...string) (*SQLStore, error) {
	p := ""
	if len(prefix) > 0 {
		p = prefix[0]
	}
	s := &SQLStore{db: db, d: dialect, plans: p + "saas_plans", addons: p + "saas_addons", offers: p + "saas_offers", prices: p + "saas_prices", cust: p + "saas_customers",
		subs: p + "saas_subscriptions"}
	for _, t := range []string{s.plans, s.addons, s.offers, s.prices, s.cust, s.subs} {
		if !database.ValidIdentifier(t) {
			return nil, fmt.Errorf("saas: invalid table name %q", t)
		}
	}
	return s, nil
}

func (s *SQLStore) q(query string) string { return s.d.Rebind(query) }

// Migrate creates the tables and indexes if they don't exist.
func (s *SQLStore) Migrate(ctx context.Context) error {
	k := s.d.KeyType()
	text := "TEXT"
	if s.d == database.MySQL {
		text = "LONGTEXT"
	}
	stmts := []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id %s PRIMARY KEY, plan_key %s NOT NULL, sort INTEGER NOT NULL DEFAULT 0,
			version INTEGER NOT NULL DEFAULT 0, body %s NOT NULL)`, s.plans, k, k, text),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id %s PRIMARY KEY, addon_key %s NOT NULL, sort INTEGER NOT NULL DEFAULT 0,
			version INTEGER NOT NULL DEFAULT 0, body %s NOT NULL)`, s.addons, k, k, text),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id %s PRIMARY KEY, offer_key %s NOT NULL,
			version INTEGER NOT NULL DEFAULT 0, body %s NOT NULL)`, s.offers, k, k, text),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id %s PRIMARY KEY, plan_id %s NOT NULL,
			version INTEGER NOT NULL DEFAULT 0, body %s NOT NULL)`, s.prices, k, k, text),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id %s PRIMARY KEY, tenant_id %s NOT NULL, name %s, email %s,
			created_at BIGINT NOT NULL, version INTEGER NOT NULL DEFAULT 0, body %s NOT NULL)`, s.cust, k, k, k, k, text),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id %s PRIMARY KEY, customer_id %s NOT NULL, tenant_id %s NOT NULL,
			plan_id %s NOT NULL, status %s NOT NULL, collection %s NOT NULL, period_end BIGINT, next_retry_at BIGINT,
			cancel_at_period_end INTEGER NOT NULL DEFAULT 0, payment_sub_id %s, pending_payment_sub_id %s,
			created_at BIGINT NOT NULL, version INTEGER NOT NULL DEFAULT 0, body %s NOT NULL)`,
			s.subs, k, k, k, k, k, k, k, k, text),
	}
	for _, q := range stmts {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	idx := []struct {
		table, name, cols string
		unique            bool
	}{
		{s.plans, "key", "plan_key", true},
		{s.addons, "key", "addon_key", true},
		{s.offers, "key", "offer_key", true},
		{s.prices, "plan", "plan_id", false},
		{s.cust, "tenant", "tenant_id", true},
		{s.cust, "created", "created_at", false},
		{s.subs, "customer", "customer_id", false},
		{s.subs, "tenant", "tenant_id, status", false},
		{s.subs, "due", "status, period_end", false},
		{s.subs, "retry", "next_retry_at", false},
		{s.subs, "psub", "payment_sub_id", false},
		{s.subs, "ppsub", "pending_payment_sub_id", false},
	}
	for _, i := range idx {
		name := i.table + "_" + i.name + "_idx"
		u := ""
		if i.unique {
			u = "UNIQUE "
		}
		q := fmt.Sprintf("CREATE %sINDEX IF NOT EXISTS %s ON %s (%s)", u, name, i.table, i.cols)
		if s.d == database.MySQL {
			q = fmt.Sprintf("CREATE %sINDEX %s ON %s (%s)", u, name, i.table, i.cols)
		}
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			if s.d == database.MySQL && strings.Contains(err.Error(), "Duplicate key name") {
				continue
			}
			return err
		}
	}
	return nil
}

func body(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func scan[T any](row interface{ Scan(...any) error }) (*T, error) {
	var b string
	if err := row.Scan(&b); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	var v T
	return &v, json.Unmarshal([]byte(b), &v)
}

func list[T any](ctx context.Context, s *SQLStore, query string, args ...any) ([]*T, error) {
	rows, err := s.db.QueryContext(ctx, s.q(query), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*T
	for rows.Next() {
		v, err := scan[T](rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// insert adds a row; a unique violation becomes ErrDuplicate when exists
// says the conflicting row is there.
func (s *SQLStore) insert(ctx context.Context, table string, cols []string, vals []any, exists func() bool) error {
	ph := strings.TrimSuffix(strings.Repeat("?, ", len(cols)), ", ")
	_, err := s.db.ExecContext(ctx, s.q("INSERT INTO "+table+" ("+strings.Join(cols, ", ")+") VALUES ("+ph+")"), vals...)
	if err != nil && exists != nil && exists() {
		return ErrDuplicate
	}
	return err
}

// update saves a row if its version is unchanged, then increments *ver.
func (s *SQLStore) update(ctx context.Context, table, id string, ver *int, cols []string, vals []any) error {
	sets := make([]string, len(cols))
	for i, c := range cols {
		sets[i] = c + " = ?"
	}
	res, err := s.db.ExecContext(ctx, s.q("UPDATE "+table+" SET "+strings.Join(sets, ", ")+", version = ? WHERE id = ? AND version = ?"),
		append(vals, *ver+1, id, *ver)...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		var one int
		if err := s.db.QueryRowContext(ctx, s.q("SELECT 1 FROM "+table+" WHERE id = ?"), id).Scan(&one); err != nil {
			return ErrNotFound
		}
		return ErrConflict
	}
	*ver++
	return nil
}

// bodyAt marshals v as it will be stored: with the incremented version.
func bodyAt(v any, ver *int) (string, error) {
	*ver++
	b, err := body(v)
	*ver--
	return b, err
}

func (s *SQLStore) CreatePlan(ctx context.Context, p *Plan) error {
	b, err := body(p)
	if err != nil {
		return err
	}
	return s.insert(ctx, s.plans, []string{"id", "plan_key", "sort", "version", "body"}, []any{p.ID, p.Key, p.Sort, p.Version, b},
		func() bool { _, err := s.PlanByKey(ctx, p.Key); return err == nil })
}

func (s *SQLStore) UpdatePlan(ctx context.Context, p *Plan) error {
	if other, err := s.PlanByKey(ctx, p.Key); err == nil && other.ID != p.ID {
		return ErrDuplicate
	}
	b, err := bodyAt(p, &p.Version)
	if err != nil {
		return err
	}
	return s.update(ctx, s.plans, p.ID, &p.Version, []string{"plan_key", "sort", "body"}, []any{p.Key, p.Sort, b})
}

func (s *SQLStore) Plan(ctx context.Context, id string) (*Plan, error) {
	return scan[Plan](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.plans+" WHERE id = ?"), id))
}

func (s *SQLStore) PlanByKey(ctx context.Context, key string) (*Plan, error) {
	return scan[Plan](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.plans+" WHERE plan_key = ?"), key))
}

func (s *SQLStore) Plans(ctx context.Context) ([]*Plan, error) {
	out, err := list[Plan](ctx, s, "SELECT body FROM "+s.plans)
	sortPlans(out)
	return out, err
}

func (s *SQLStore) CreateAddon(ctx context.Context, a *Addon) error {
	b, err := body(a)
	if err != nil {
		return err
	}
	return s.insert(ctx, s.addons, []string{"id", "addon_key", "sort", "version", "body"}, []any{a.ID, a.Key, a.Sort, a.Version, b},
		func() bool { _, err := s.AddonByKey(ctx, a.Key); return err == nil })
}

func (s *SQLStore) UpdateAddon(ctx context.Context, a *Addon) error {
	if other, err := s.AddonByKey(ctx, a.Key); err == nil && other.ID != a.ID {
		return ErrDuplicate
	}
	b, err := bodyAt(a, &a.Version)
	if err != nil {
		return err
	}
	return s.update(ctx, s.addons, a.ID, &a.Version, []string{"addon_key", "sort", "body"}, []any{a.Key, a.Sort, b})
}

func (s *SQLStore) Addon(ctx context.Context, id string) (*Addon, error) {
	return scan[Addon](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.addons+" WHERE id = ?"), id))
}

func (s *SQLStore) AddonByKey(ctx context.Context, key string) (*Addon, error) {
	return scan[Addon](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.addons+" WHERE addon_key = ?"), key))
}

func (s *SQLStore) Addons(ctx context.Context) ([]*Addon, error) {
	out, err := list[Addon](ctx, s, "SELECT body FROM "+s.addons)
	sortAddons(out)
	return out, err
}

func (s *SQLStore) CreatePrice(ctx context.Context, p *Price) error {
	b, err := body(p)
	if err != nil {
		return err
	}
	return s.insert(ctx, s.prices, []string{"id", "plan_id", "version", "body"}, []any{p.ID, p.PlanID, p.Version, b}, nil)
}

func (s *SQLStore) UpdatePrice(ctx context.Context, p *Price) error {
	b, err := bodyAt(p, &p.Version)
	if err != nil {
		return err
	}
	return s.update(ctx, s.prices, p.ID, &p.Version, []string{"body"}, []any{b})
}

func (s *SQLStore) Price(ctx context.Context, id string) (*Price, error) {
	return scan[Price](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.prices+" WHERE id = ?"), id))
}

func (s *SQLStore) Prices(ctx context.Context, planID string) ([]*Price, error) {
	q, args := "SELECT body FROM "+s.prices, []any{}
	if planID != "" {
		q += " WHERE plan_id = ?"
		args = append(args, planID)
	}
	out, err := list[Price](ctx, s, q, args...)
	sortPrices(out)
	return out, err
}

func (s *SQLStore) CreateCustomer(ctx context.Context, c *Customer) error {
	b, err := body(c)
	if err != nil {
		return err
	}
	return s.insert(ctx, s.cust, []string{"id", "tenant_id", "name", "email", "created_at", "version", "body"},
		[]any{c.ID, c.TenantID, c.Name, c.Email, c.CreatedAt.UnixMilli(), c.Version, b},
		func() bool { _, err := s.CustomerByTenant(ctx, c.TenantID); return err == nil })
}

func (s *SQLStore) UpdateCustomer(ctx context.Context, c *Customer) error {
	b, err := bodyAt(c, &c.Version)
	if err != nil {
		return err
	}
	return s.update(ctx, s.cust, c.ID, &c.Version, []string{"name", "email", "body"}, []any{c.Name, c.Email, b})
}

func (s *SQLStore) Customer(ctx context.Context, id string) (*Customer, error) {
	return scan[Customer](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.cust+" WHERE id = ?"), id))
}

func (s *SQLStore) CustomerByTenant(ctx context.Context, tenantID string) (*Customer, error) {
	return scan[Customer](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.cust+" WHERE tenant_id = ?"), tenantID))
}

func likeArg(q string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(strings.TrimSpace(q))) + "%"
}

func limit(page, perPage int) string {
	if perPage <= 0 {
		return ""
	}
	if page < 1 {
		page = 1
	}
	return " LIMIT " + strconv.Itoa(perPage) + " OFFSET " + strconv.Itoa((page-1)*perPage)
}

func (s *SQLStore) Customers(ctx context.Context, q CustomerQuery) ([]*Customer, int, error) {
	where, args := "", []any{}
	if strings.TrimSpace(q.Search) != "" {
		like := likeArg(q.Search)
		where = ` WHERE (LOWER(id) LIKE ? ESCAPE '\' OR LOWER(tenant_id) LIKE ? ESCAPE '\' OR LOWER(name) LIKE ? ESCAPE '\' OR LOWER(email) LIKE ? ESCAPE '\')`
		args = []any{like, like, like, like}
	}
	var n int
	if err := s.db.QueryRowContext(ctx, s.q("SELECT COUNT(*) FROM "+s.cust+where), args...).Scan(&n); err != nil {
		return nil, 0, err
	}
	out, err := list[Customer](ctx, s, "SELECT body FROM "+s.cust+where+" ORDER BY created_at DESC, id DESC"+limit(q.Page, q.PerPage), args...)
	return out, n, err
}

func millis(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

func nullStr(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func subCols(sub *Subscription, b string) ([]string, []any) {
	return []string{"customer_id", "tenant_id", "plan_id", "status", "collection", "period_end", "next_retry_at",
			"cancel_at_period_end", "payment_sub_id", "pending_payment_sub_id", "body"},
		[]any{sub.CustomerID, sub.TenantID, sub.PlanID, string(sub.Status), string(sub.Collection), millis(sub.CurrentPeriodEnd),
			millis(sub.NextRetryAt), b2i(sub.CancelAtPeriodEnd), nullStr(sub.PaymentSubscriptionID), nullStr(sub.PendingPaymentSubID), b}
}

func (s *SQLStore) CreateSubscription(ctx context.Context, sub *Subscription) error {
	b, err := body(sub)
	if err != nil {
		return err
	}
	cols, vals := subCols(sub, b)
	return s.insert(ctx, s.subs, append([]string{"id", "created_at", "version"}, cols...),
		append([]any{sub.ID, sub.CreatedAt.UnixMilli(), sub.Version}, vals...), nil)
}

func (s *SQLStore) UpdateSubscription(ctx context.Context, sub *Subscription) error {
	b, err := bodyAt(sub, &sub.Version)
	if err != nil {
		return err
	}
	cols, vals := subCols(sub, b)
	return s.update(ctx, s.subs, sub.ID, &sub.Version, cols, vals)
}

func (s *SQLStore) Subscription(ctx context.Context, id string) (*Subscription, error) {
	return scan[Subscription](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.subs+" WHERE id = ?"), id))
}

func (s *SQLStore) SubscriptionByPaymentSub(ctx context.Context, id string) (*Subscription, error) {
	if id == "" {
		return nil, ErrNotFound
	}
	return scan[Subscription](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.subs+
		" WHERE payment_sub_id = ? OR pending_payment_sub_id = ? LIMIT 1"), id, id))
}

var liveStatuses = []any{string(Trialing), string(Active), string(PastDue)}

func (s *SQLStore) Subscriptions(ctx context.Context, q SubscriptionQuery) ([]*Subscription, int, error) {
	var conds []string
	var args []any
	eq := func(col, v string) {
		if v != "" {
			conds, args = append(conds, col+" = ?"), append(args, v)
		}
	}
	eq("customer_id", q.CustomerID)
	eq("tenant_id", q.TenantID)
	eq("plan_id", q.PlanID)
	eq("status", string(q.Status))
	if q.Live {
		conds, args = append(conds, "status IN (?, ?, ?)"), append(args, liveStatuses...)
	}
	if strings.TrimSpace(q.Search) != "" {
		like := likeArg(q.Search)
		conds, args = append(conds, `(LOWER(id) LIKE ? ESCAPE '\' OR LOWER(tenant_id) LIKE ? ESCAPE '\')`), append(args, like, like)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	var n int
	if err := s.db.QueryRowContext(ctx, s.q("SELECT COUNT(*) FROM "+s.subs+where), args...).Scan(&n); err != nil {
		return nil, 0, err
	}
	out, err := list[Subscription](ctx, s, "SELECT body FROM "+s.subs+where+" ORDER BY created_at DESC, id DESC"+limit(q.Page, q.PerPage), args...)
	return out, n, err
}

func (s *SQLStore) DueSubscriptions(ctx context.Context, now time.Time, max int) ([]*Subscription, error) {
	t := now.UnixMilli()
	rows, err := list[Subscription](ctx, s, "SELECT body FROM "+s.subs+
		" WHERE status IN (?, ?, ?) AND ((next_retry_at IS NOT NULL AND next_retry_at <= ?) OR"+
		" (period_end IS NOT NULL AND period_end <= ? AND (collection <> ? OR cancel_at_period_end = 1)))"+
		" ORDER BY period_end"+limit(1, max), append(liveStatuses, t, t, string(CollectGateway))...)
	if err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, r := range rows {
		if due(r, now) {
			out = append(out, r)
		}
	}
	return out, nil
}

func (s *SQLStore) CreateOffer(ctx context.Context, o *Offer) error {
	b, err := body(o)
	if err != nil {
		return err
	}
	return s.insert(ctx, s.offers, []string{"id", "offer_key", "version", "body"}, []any{o.ID, o.Key, o.Version, b},
		func() bool { _, err := s.OfferByKey(ctx, o.Key); return err == nil })
}

func (s *SQLStore) UpdateOffer(ctx context.Context, o *Offer) error {
	if other, err := s.OfferByKey(ctx, o.Key); err == nil && other.ID != o.ID {
		return ErrDuplicate
	}
	b, err := bodyAt(o, &o.Version)
	if err != nil {
		return err
	}
	return s.update(ctx, s.offers, o.ID, &o.Version, []string{"offer_key", "body"}, []any{o.Key, b})
}

func (s *SQLStore) Offer(ctx context.Context, id string) (*Offer, error) {
	return scan[Offer](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.offers+" WHERE id = ?"), id))
}

func (s *SQLStore) OfferByKey(ctx context.Context, key string) (*Offer, error) {
	return scan[Offer](s.db.QueryRowContext(ctx, s.q("SELECT body FROM "+s.offers+" WHERE offer_key = ?"), key))
}

func (s *SQLStore) Offers(ctx context.Context) ([]*Offer, error) {
	out, err := list[Offer](ctx, s, "SELECT body FROM "+s.offers)
	sortOffers(out)
	return out, err
}
