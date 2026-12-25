package referrals

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/hmmdlthf/golaravel/pkg/database"
)

// SQLStore keeps the program in three tables (saas_referral_settings,
// saas_referral_members and saas_referrals, with the given prefix) on SQLite,
// MySQL or Postgres. Searchable fields are columns; the record is a JSON body.
type SQLStore struct {
	db                       *sql.DB
	d                        database.Dialect
	setting, members, joined string
}

// NewSQLStore returns the store; call Migrate before use.
func NewSQLStore(db *sql.DB, dialect database.Dialect, prefix ...string) (*SQLStore, error) {
	p := ""
	if len(prefix) > 0 {
		p = prefix[0]
	}
	s := &SQLStore{db: db, d: dialect, setting: p + "saas_referral_settings", members: p + "saas_referral_members",
		joined: p + "saas_referrals"}
	for _, t := range []string{s.setting, s.members, s.joined} {
		if !database.ValidIdentifier(t) {
			return nil, fmt.Errorf("referrals: invalid table name %q", t)
		}
	}
	return s, nil
}

// Migrate creates the tables and indexes if they don't exist.
func (s *SQLStore) Migrate(ctx context.Context) error {
	k, text := s.d.KeyType(), "TEXT"
	if s.d == database.MySQL {
		text = "LONGTEXT"
	}
	stmts := []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id %s PRIMARY KEY, version INTEGER NOT NULL DEFAULT 0, body %s NOT NULL)`,
			s.setting, k, text),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id %s PRIMARY KEY, code %s NOT NULL, version INTEGER NOT NULL DEFAULT 0,
			body %s NOT NULL)`, s.members, k, k, text),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id %s PRIMARY KEY, referrer %s NOT NULL, friend %s NOT NULL, status %s NOT NULL,
			review INTEGER NOT NULL DEFAULT 0, search %s NOT NULL, next_at BIGINT, created_at BIGINT NOT NULL,
			version INTEGER NOT NULL DEFAULT 0, body %s NOT NULL)`, s.joined, k, k, k, k, text, text),
	}
	for _, q := range stmts {
		if _, err := s.db.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	for _, i := range []struct {
		table, name, cols string
		unique            bool
	}{
		{s.members, "code", "code", true},
		{s.joined, "friend", "friend", true},
		{s.joined, "referrer", "referrer, created_at", false},
		{s.joined, "status", "status, created_at", false},
		{s.joined, "next", "next_at", false},
	} {
		u, ine := "", "IF NOT EXISTS "
		if i.unique {
			u = "UNIQUE "
		}
		if s.d == database.MySQL {
			ine = ""
		}
		_, err := s.db.ExecContext(ctx, fmt.Sprintf("CREATE %sINDEX %s%s_%s_idx ON %s (%s)", u, ine, i.table, i.name, i.table, i.cols))
		if err != nil && (s.d != database.MySQL || !strings.Contains(err.Error(), "Duplicate key name")) {
			return err
		}
	}
	return nil
}

func one[T any](ctx context.Context, s *SQLStore, table, col, val string) (*T, error) {
	var body string
	err := s.db.QueryRowContext(ctx, s.d.Rebind("SELECT body FROM "+table+" WHERE "+col+" = ?"), val).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var v T
	return &v, json.Unmarshal([]byte(body), &v)
}

func (s *SQLStore) insert(ctx context.Context, table string, cols string, vals ...any) error {
	_, err := s.db.ExecContext(ctx, s.d.Rebind("INSERT INTO "+table+" ("+cols+") VALUES ("+
		strings.TrimSuffix(strings.Repeat("?, ", len(vals)), ", ")+")"), vals...)
	return err
}

// update writes a row whose version is still ver.
func (s *SQLStore) update(ctx context.Context, table, sets, id string, ver int, vals ...any) error {
	res, err := s.db.ExecContext(ctx, s.d.Rebind("UPDATE "+table+" SET "+sets+", version = ? WHERE id = ? AND version = ?"),
		append(vals, ver+1, id, ver)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrConflict
	}
	return nil
}

func jsonOf(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

func (s *SQLStore) settings(ctx context.Context) (Settings, error) {
	got, err := one[Settings](ctx, s, s.setting, "id", "settings")
	if err != nil {
		return Settings{}, err
	}
	return *got, nil
}

func (s *SQLStore) saveSettings(ctx context.Context, v Settings) error {
	ver := v.Version
	v.Version++
	body, err := jsonOf(v)
	if err != nil {
		return err
	}
	if ver > 0 {
		return s.update(ctx, s.setting, "body = ?", "settings", ver, body)
	}
	if err := s.insert(ctx, s.setting, "id, version, body", "settings", v.Version, body); err != nil {
		if _, gerr := s.settings(ctx); gerr == nil {
			return ErrConflict
		}
		return err
	}
	return nil
}

func (s *SQLStore) member(ctx context.Context, col, val string) (*Member, error) {
	return one[Member](ctx, s, s.members, col, val)
}

func (s *SQLStore) addMember(ctx context.Context, m *Member) error {
	body, err := jsonOf(m)
	if err != nil {
		return err
	}
	return s.insert(ctx, s.members, "id, code, version, body", m.Account, m.Code, m.Version, body)
}

func (s *SQLStore) saveMember(ctx context.Context, m *Member) error {
	ver := m.Version
	m.Version++
	body, err := jsonOf(m)
	if err == nil {
		err = s.update(ctx, s.members, "code = ?, body = ?", m.Account, ver, m.Code, body)
	}
	if err != nil {
		m.Version = ver
	}
	return err
}

func (s *SQLStore) referral(ctx context.Context, col, val string) (*Referral, error) {
	return one[Referral](ctx, s, s.joined, col, val)
}

func searchOf(r *Referral) string {
	return strings.ToLower(r.ReferrerName + " " + r.FriendName + " " + r.Code)
}

func nextOf(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

func review(r *Referral) int {
	if r.Review != "" {
		return 1
	}
	return 0
}

func (s *SQLStore) add(ctx context.Context, r *Referral, next time.Time) error {
	body, err := jsonOf(r)
	if err != nil {
		return err
	}
	return s.insert(ctx, s.joined, "id, referrer, friend, status, review, search, next_at, created_at, version, body",
		r.ID, r.Referrer, r.Friend, string(r.Status), review(r), searchOf(r), nextOf(next), r.CreatedAt.UnixMilli(), r.Version, body)
}

func (s *SQLStore) save(ctx context.Context, r *Referral, next time.Time) error {
	ver := r.Version
	r.Version++
	body, err := jsonOf(r)
	if err == nil {
		err = s.update(ctx, s.joined, "status = ?, review = ?, search = ?, next_at = ?, body = ?", r.ID, ver,
			string(r.Status), review(r), searchOf(r), nextOf(next), body)
	}
	if err != nil {
		r.Version = ver
	}
	return err
}

func (s *SQLStore) due(ctx context.Context, now time.Time, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, s.d.Rebind("SELECT id FROM "+s.joined+" WHERE next_at <= ? ORDER BY next_at LIMIT ?"),
		now.UnixMilli(), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

func (s *SQLStore) list(ctx context.Context, q Query) ([]*Referral, int, error) {
	where, args := []string{"1 = 1"}, []any{}
	if q.Referrer != "" {
		where, args = append(where, "referrer = ?"), append(args, q.Referrer)
	}
	if q.Status != "" {
		where, args = append(where, "status = ?"), append(args, string(q.Status))
	}
	if q.Review {
		where = append(where, "review = 1")
	}
	if t := strings.ToLower(strings.TrimSpace(q.Search)); t != "" {
		where, args = append(where, "search LIKE ? ESCAPE '!'"),
			append(args, "%"+strings.NewReplacer("!", "!!", "%", "!%", "_", "!_").Replace(t)+"%")
	}
	from := " FROM " + s.joined + " WHERE " + strings.Join(where, " AND ")
	total := 0
	if err := s.db.QueryRowContext(ctx, s.d.Rebind("SELECT COUNT(*)"+from), args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	query := "SELECT body" + from + " ORDER BY created_at DESC, id"
	if q.PerPage > 0 {
		query += fmt.Sprintf(" LIMIT %d OFFSET %d", q.PerPage, max(q.Page-1, 0)*q.PerPage)
	}
	rows, err := s.db.QueryContext(ctx, s.d.Rebind(query), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []*Referral
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, 0, err
		}
		r := &Referral{}
		if err := json.Unmarshal([]byte(body), r); err != nil {
			return nil, 0, err
		}
		out = append(out, r)
	}
	return out, total, rows.Err()
}
