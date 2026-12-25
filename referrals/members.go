package referrals

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	gcontext "github.com/hmmdlthf/golaravel/pkg/context"
	"github.com/hmmdlthf/golaravel/pkg/router"
)

const (
	cookieName = "saas_invite"
	// letters and digits that aren't mistaken for one another, without
	// vowels so that no words come out
	codeChars = "23456789BCDFGHJKMNPQRSTVWXZ"
)

// Member returns an account's code, making one the first time.
func (m *Manager) Member(ctx context.Context, account string) (*Member, error) {
	if account == "" {
		return nil, fmt.Errorf("%w: an account is needed", ErrInvalid)
	}
	got, err := m.store.member(ctx, "id", account)
	if !errors.Is(err, ErrNotFound) {
		return got, err
	}
	base := codeBase(m.name(ctx, account))
	for range 8 {
		mem := &Member{Account: account, Code: base + "-" + randomCode(4), CreatedAt: m.o.Now()}
		if m.o.CodeTaken != nil && m.o.CodeTaken(ctx, mem.Code) {
			continue
		}
		if err = m.store.addMember(ctx, mem); err == nil {
			return mem, nil
		}
		if got, gerr := m.store.member(ctx, "id", account); gerr == nil {
			return got, nil // made meanwhile
		}
		if _, gerr := m.store.member(ctx, "code", mem.Code); gerr != nil {
			return nil, err // not a code that is taken
		}
	}
	return nil, fmt.Errorf("%w: no free code", ErrConflict)
}

// Block stops (or allows again) an account's code. Referrals it made stay.
func (m *Manager) Block(ctx context.Context, account string, blocked bool) error {
	mem, err := m.Member(ctx, account)
	if err != nil || mem.Blocked == blocked {
		return err
	}
	mem.Blocked = blocked
	return m.store.saveMember(ctx, mem)
}

// ByCode finds the member with a code, however it was typed.
func (m *Manager) ByCode(ctx context.Context, code string) (*Member, error) {
	code = cleanCode(code)
	if code == "" {
		return nil, ErrNotFound
	}
	return m.store.member(ctx, "code", code)
}

func cleanCode(s string) string {
	s = strings.ToUpper(strings.Join(strings.Fields(s), ""))
	if len(s) > 40 {
		return ""
	}
	for _, r := range s {
		if (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '-' {
			return ""
		}
	}
	return s
}

// codeBase is the start of an account's code: its name's first word.
func codeBase(name string) string {
	var sb strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(name)) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
		} else if sb.Len() >= 3 {
			break
		}
		if sb.Len() == 10 {
			break
		}
	}
	if sb.Len() < 2 {
		return "FRIEND"
	}
	return sb.String()
}

func randomCode(n int) string {
	out := make([]byte, 0, n)
	buf := make([]byte, 1)
	for len(out) < n {
		_, _ = rand.Read(buf)
		if i := int(buf[0]); i < 256/len(codeChars)*len(codeChars) {
			out = append(out, codeChars[i%len(codeChars)])
		}
	}
	return string(out)
}

// Link is a member's link to share.
func (m *Manager) Link(mem *Member) string { return m.o.BaseURL + "/i/" + mem.Code }

// Invitation is what a newcomer sees of the customer that invited it.
type Invitation struct {
	Code string
	Name string // who invites
	// Reward the newcomer gets, "" when none.
	Reward string
}

// Invitation reads a code for a newcomer who will be billed in currency.
func (m *Manager) Invitation(ctx context.Context, code, currency string) (*Invitation, error) {
	s, err := m.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if !s.Enabled {
		return nil, ErrDisabled
	}
	mem, err := m.ByCode(ctx, code)
	if err != nil {
		return nil, err
	}
	if mem.Blocked {
		return nil, ErrNotFound
	}
	if ok, err := m.eligible(ctx, mem.Account); err != nil {
		return nil, err
	} else if !ok {
		return nil, ErrNotEligible
	}
	return &Invitation{Code: mem.Code, Name: m.name(ctx, mem.Account), Reward: m.Text(m.promise(s.Friend, currency))}, nil
}

// Routes serves the links: GET /i/:code remembers the code in a cookie and
// goes on to Options.Landing.
func (m *Manager) Routes(r router.RouteRegistrar) { r.GET("/i/:code", m.open) }

func (m *Manager) open(c *gcontext.Context) error {
	ctx := c.Context()
	s, err := m.Settings(ctx)
	if err != nil {
		m.log.Error("referrals: settings", "error", err)
	}
	if mem, err := m.ByCode(ctx, c.Param("code")); err == nil && !mem.Blocked && s.Enabled {
		http.SetCookie(&c.Response, &http.Cookie{Name: cookieName, Path: "/", HttpOnly: true, SameSite: http.SameSiteLaxMode,
			Value: mem.Code + "." + strconv.FormatInt(m.o.Now().UnixMilli(), 10), MaxAge: linkDays(s) * 24 * 3600,
			Secure: c.Request.TLS != nil || strings.HasPrefix(m.o.BaseURL, "https://")})
	}
	c.SetHeader("Cache-Control", "no-store")
	to := m.o.Landing
	if to == "" {
		to = m.o.BaseURL + "/"
	}
	return c.Redirect(http.StatusFound, to)
}

func linkDays(s Settings) int {
	if s.LinkDays <= 0 {
		return 60
	}
	return s.LinkDays
}

// Click is an opened link.
type Click struct {
	Code string
	At   time.Time
}

// From is the last link the browser opened, if any.
func (m *Manager) From(r *http.Request) (Click, bool) {
	ck, err := r.Cookie(cookieName)
	if err != nil {
		return Click{}, false
	}
	code, at, _ := strings.Cut(ck.Value, ".")
	ms, err := strconv.ParseInt(at, 10, 64)
	if err != nil || cleanCode(code) == "" {
		return Click{}, false
	}
	return Click{Code: cleanCode(code), At: time.UnixMilli(ms)}, true
}
