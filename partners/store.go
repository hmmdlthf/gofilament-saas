package partners

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golaravel/golaravel/pkg/database"
)

// Doc is a stored record: a JSON body plus the columns it is looked up by.
// Every partner-program record (partners, tiers, agreements, acceptances,
// programs, codes, attributions, commissions, payouts, invites, settings)
// is a Doc of its own Kind, so one Store serves them all.
type Doc struct {
	Kind    string
	ID      string
	Version int
	// K1..K4 are equality lookups; what they hold depends on the kind.
	K1, K2, K3, K4 string
	// Uniq, when set, is unique within the kind (one live attribution per
	// tenant, one commission per invoice and partner).
	Uniq string
	// Search is lowercased free text for searches.
	Search string
	// Due is a time the record is due at (a commission's hold end), or zero.
	Due       time.Time
	CreatedAt time.Time
	Body      []byte
}

// Filter selects docs of one kind. Empty fields match anything.
type Filter struct {
	K1, K2, K3, K4 string
	// K2In matches any of the values in K2 (statuses, say).
	K2In   []string
	Search string
	// DueBy matches docs with a Due at or before it.
	DueBy   time.Time
	Page    int
	PerPage int
	// Oldest lists oldest first; default newest first.
	Oldest bool
}

// Store keeps docs. MemoryStore and SQLStore implement it. Update saves a
// doc only if its stored Version is still d.Version, then increments it;
// otherwise ErrConflict.
type Store interface {
	Create(ctx context.Context, d *Doc) error // ErrDuplicate for a used ID or Uniq
	Update(ctx context.Context, d *Doc) error
	Get(ctx context.Context, kind, id string) (*Doc, error)
	Find(ctx context.Context, kind string, f Filter) ([]*Doc, int, error)
}

func (f Filter) match(d *Doc) bool {
	eq := func(want, got string) bool { return want == "" || want == got }
	if !eq(f.K1, d.K1) || !eq(f.K2, d.K2) || !eq(f.K3, d.K3) || !eq(f.K4, d.K4) {
		return false
	}
	if len(f.K2In) > 0 {
		ok := false
		for _, v := range f.K2In {
			ok = ok || v == d.K2
		}
		if !ok {
			return false
		}
	}
	if !f.DueBy.IsZero() && (d.Due.IsZero() || d.Due.After(f.DueBy)) {
		return false
	}
	s := strings.ToLower(strings.TrimSpace(f.Search))
	return s == "" || strings.Contains(d.Search, s) || strings.Contains(strings.ToLower(d.ID), s)
}

// MemoryStore keeps docs in memory, for tests and demos.
type MemoryStore struct {
	mu   sync.RWMutex
	docs map[string]map[string]Doc
}

// NewMemoryStore returns an empty MemoryStore.
func NewMemoryStore() *MemoryStore { return &MemoryStore{docs: map[string]map[string]Doc{}} }

func (s *MemoryStore) Create(_ context.Context, d *Doc) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.docs[d.Kind]
	if m == nil {
		m = map[string]Doc{}
		s.docs[d.Kind] = m
	}
	if _, ok := m[d.ID]; ok {
		return ErrDuplicate
	}
	if d.Uniq != "" {
		for _, x := range m {
			if x.Uniq == d.Uniq {
				return ErrDuplicate
			}
		}
	}
	c := *d
	c.Body = append([]byte(nil), d.Body...)
	m[d.ID] = c
	return nil
}

func (s *MemoryStore) Update(_ context.Context, d *Doc) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.docs[d.Kind][d.ID]
	if !ok {
		return ErrNotFound
	}
	if cur.Version != d.Version {
		return ErrConflict
	}
	if d.Uniq != "" {
		for id, x := range s.docs[d.Kind] {
			if id != d.ID && x.Uniq == d.Uniq {
				return ErrDuplicate
			}
		}
	}
	c := *d
	c.Body = append([]byte(nil), d.Body...)
	c.Version++
	c.CreatedAt = cur.CreatedAt
	s.docs[d.Kind][d.ID] = c
	d.Version++
	return nil
}

func (s *MemoryStore) Get(_ context.Context, kind, id string) (*Doc, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.docs[kind][id]
	if !ok {
		return nil, ErrNotFound
	}
	d.Body = append([]byte(nil), d.Body...)
	return &d, nil
}

func (s *MemoryStore) Find(_ context.Context, kind string, f Filter) ([]*Doc, int, error) {
	s.mu.RLock()
	var out []*Doc
	for _, d := range s.docs[kind] {
		if f.match(&d) {
			c := d
			c.Body = append([]byte(nil), d.Body...)
			out = append(out, &c)
		}
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.CreatedAt.Equal(b.CreatedAt) {
			if f.Oldest {
				return a.CreatedAt.Before(b.CreatedAt)
			}
			return a.CreatedAt.After(b.CreatedAt)
		}
		if f.Oldest {
			return a.ID < b.ID
		}
		return a.ID > b.ID
	})
	n := len(out)
	if f.PerPage > 0 {
		page := max(f.Page, 1)
		from := (page - 1) * f.PerPage
		if from >= len(out) {
			return nil, n, nil
		}
		out = out[from:min(from+f.PerPage, len(out))]
	}
	return out, n, nil
}

// SQLStore keeps docs in one table (partner_docs, with the given prefix) on
// SQLite, MySQL or Postgres.
type SQLStore struct {
	db    *sql.DB
	d     database.Dialect
	table string
}

// NewSQLStore returns the store; call Migrate before use.
func NewSQLStore(db *sql.DB, dialect database.Dialect, prefix ...string) (*SQLStore, error) {
	p := ""
	if len(prefix) > 0 {
		p = prefix[0]
	}
	s := &SQLStore{db: db, d: dialect, table: p + "partner_docs"}
	if !database.ValidIdentifier(s.table) {
		return nil, fmt.Errorf("partners: invalid table name %q", s.table)
	}
	return s, nil
}

func (s *SQLStore) q(query string) string { return s.d.Rebind(query) }

// Migrate creates the table and its indexes if they don't exist.
func (s *SQLStore) Migrate(ctx context.Context) error {
	k := s.d.KeyType()
	text, search := "TEXT", "TEXT"
	if s.d == database.MySQL {
		text, search = "LONGTEXT", "VARCHAR(1000)"
	}
	if _, err := s.db.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (kind %s NOT NULL, id %s NOT NULL,
		k1 %s, k2 %s, k3 %s, k4 %s, uniq %s, search %s, due BIGINT, created_at BIGINT NOT NULL,
		version INTEGER NOT NULL DEFAULT 0, body %s NOT NULL, PRIMARY KEY (kind, id))`,
		s.table, k, k, k, k, k, k, k, search, text)); err != nil {
		return err
	}
	idx := []struct {
		name, cols string
		unique     bool
	}{
		{"k1", "kind, k1", false}, {"k2", "kind, k2", false}, {"k3", "kind, k3", false}, {"k4", "kind, k4", false},
		{"uniq", "kind, uniq", true}, {"due", "kind, due", false}, {"created", "kind, created_at", false},
	}
	for _, i := range idx {
		name := s.table + "_" + i.name + "_idx"
		u := ""
		if i.unique {
			u = "UNIQUE "
		}
		q := fmt.Sprintf("CREATE %sINDEX IF NOT EXISTS %s ON %s (%s)", u, name, s.table, i.cols)
		if s.d == database.MySQL {
			q = fmt.Sprintf("CREATE %sINDEX %s ON %s (%s)", u, name, s.table, i.cols)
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

func nullStr(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func millis(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

func (s *SQLStore) Create(ctx context.Context, d *Doc) error {
	_, err := s.db.ExecContext(ctx, s.q("INSERT INTO "+s.table+
		" (kind, id, k1, k2, k3, k4, uniq, search, due, created_at, version, body) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"),
		d.Kind, d.ID, nullStr(d.K1), nullStr(d.K2), nullStr(d.K3), nullStr(d.K4), nullStr(d.Uniq), d.Search, millis(d.Due),
		d.CreatedAt.UnixMilli(), d.Version, string(d.Body))
	if err != nil {
		if _, gerr := s.Get(ctx, d.Kind, d.ID); gerr == nil {
			return ErrDuplicate
		}
		if d.Uniq != "" {
			var one int
			if s.db.QueryRowContext(ctx, s.q("SELECT 1 FROM "+s.table+" WHERE kind = ? AND uniq = ?"), d.Kind, d.Uniq).Scan(&one) == nil {
				return ErrDuplicate
			}
		}
	}
	return err
}

func (s *SQLStore) Update(ctx context.Context, d *Doc) error {
	res, err := s.db.ExecContext(ctx, s.q("UPDATE "+s.table+
		" SET k1 = ?, k2 = ?, k3 = ?, k4 = ?, uniq = ?, search = ?, due = ?, body = ?, version = ? WHERE kind = ? AND id = ? AND version = ?"),
		nullStr(d.K1), nullStr(d.K2), nullStr(d.K3), nullStr(d.K4), nullStr(d.Uniq), d.Search, millis(d.Due), string(d.Body),
		d.Version+1, d.Kind, d.ID, d.Version)
	if err != nil {
		if d.Uniq != "" {
			var id string
			if s.db.QueryRowContext(ctx, s.q("SELECT id FROM "+s.table+" WHERE kind = ? AND uniq = ?"), d.Kind, d.Uniq).Scan(&id) == nil && id != d.ID {
				return ErrDuplicate
			}
		}
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		if _, err := s.Get(ctx, d.Kind, d.ID); err != nil {
			return ErrNotFound
		}
		return ErrConflict
	}
	d.Version++
	return nil
}

const docCols = "kind, id, k1, k2, k3, k4, uniq, search, due, created_at, version, body"

func scanDoc(row interface{ Scan(...any) error }) (*Doc, error) {
	var d Doc
	var k1, k2, k3, k4, uniq, search sql.NullString
	var due sql.NullInt64
	var created int64
	var body string
	if err := row.Scan(&d.Kind, &d.ID, &k1, &k2, &k3, &k4, &uniq, &search, &due, &created, &d.Version, &body); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	d.K1, d.K2, d.K3, d.K4, d.Uniq, d.Search = k1.String, k2.String, k3.String, k4.String, uniq.String, search.String
	if due.Valid {
		d.Due = time.UnixMilli(due.Int64).UTC()
	}
	d.CreatedAt = time.UnixMilli(created).UTC()
	d.Body = []byte(body)
	return &d, nil
}

func (s *SQLStore) Get(ctx context.Context, kind, id string) (*Doc, error) {
	return scanDoc(s.db.QueryRowContext(ctx, s.q("SELECT "+docCols+" FROM "+s.table+" WHERE kind = ? AND id = ?"), kind, id))
}

func (s *SQLStore) Find(ctx context.Context, kind string, f Filter) ([]*Doc, int, error) {
	conds, args := []string{"kind = ?"}, []any{kind}
	for _, c := range []struct{ col, v string }{{"k1", f.K1}, {"k2", f.K2}, {"k3", f.K3}, {"k4", f.K4}} {
		if c.v != "" {
			conds, args = append(conds, c.col+" = ?"), append(args, c.v)
		}
	}
	if len(f.K2In) > 0 {
		conds = append(conds, "k2 IN ("+strings.TrimSuffix(strings.Repeat("?, ", len(f.K2In)), ", ")+")")
		for _, v := range f.K2In {
			args = append(args, v)
		}
	}
	if !f.DueBy.IsZero() {
		conds, args = append(conds, "due IS NOT NULL AND due <= ?"), append(args, f.DueBy.UnixMilli())
	}
	if q := strings.ToLower(strings.TrimSpace(f.Search)); q != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(q) + "%"
		conds, args = append(conds, `(search LIKE ? ESCAPE '\' OR LOWER(id) LIKE ? ESCAPE '\')`), append(args, like, like)
	}
	where := " WHERE " + strings.Join(conds, " AND ")
	var n int
	if err := s.db.QueryRowContext(ctx, s.q("SELECT COUNT(*) FROM "+s.table+where), args...).Scan(&n); err != nil {
		return nil, 0, err
	}
	order := " ORDER BY created_at DESC, id DESC"
	if f.Oldest {
		order = " ORDER BY created_at, id"
	}
	lim := ""
	if f.PerPage > 0 {
		lim = " LIMIT " + strconv.Itoa(f.PerPage) + " OFFSET " + strconv.Itoa((max(f.Page, 1)-1)*f.PerPage)
	}
	rows, err := s.db.QueryContext(ctx, s.q("SELECT "+docCols+" FROM "+s.table+where+order+lim), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []*Doc
	for rows.Next() {
		d, err := scanDoc(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, d)
	}
	return out, n, rows.Err()
}
