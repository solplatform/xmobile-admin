package domaincap

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/xrpchange/xmobile-admin/internal/dnsquota"
	"github.com/xrpchange/xmobile-admin/internal/store"
)

var (
	ErrDomainDisabled   = errors.New("domain_disabled")
	ErrDomainQuotaCheck = errors.New("domain_quota_check_failed")
)

// FallbackMaxAccounts is used when the catalog quota is unavailable
// (no DNS hash / network error) so non-catalog domains keep working without
// blocking admin creation with domain_quota_check_failed (503).
const FallbackMaxAccounts = 9999

func fallbackQuota() dnsquota.Result {
	return dnsquota.Result{
		Managed: true,
		Payload: dnsquota.Payload{
			Enabled:     true,
			MaxAccounts: FallbackMaxAccounts,
		},
	}
}

// AccountLimitError carries the license numbers so the API can surface a
// meaningful message (domain, current exposure, projected exposure).
type AccountLimitError struct {
	Domain      string
	MaxAccounts int
	Current     int
	Projected   int
}

func (e *AccountLimitError) Error() string {
	return fmt.Sprintf("domain_account_limit: domain=%s max_accounts=%d current=%d projected=%d",
		e.Domain, e.MaxAccounts, e.Current, e.Projected)
}

// quotaCacheTTL: кэш account-quota из каталога — обновление раз в час.
const quotaCacheTTL = time.Hour

type quotaCacheEntry struct {
	res   dnsquota.Result
	until time.Time
}

// Guard decides whether list/create/allocate may proceed for this domain.
type Guard struct {
	Store *store.Store
	DNS   *dnsquota.Client
	Log   *log.Logger

	mu    sync.RWMutex
	cache map[string]quotaCacheEntry
}

// AllowList returns nil if listing is allowed. Listing stays available while
// the domain is enabled: reaching the quota must never hide the existing tree
// (admins still need to manage their accounts).
func (g *Guard) AllowList(ctx context.Context, domain string) error {
	res, err := g.fetchCached(ctx, domain)
	if err != nil {
		return ErrDomainQuotaCheck
	}
	if !res.Managed {
		return nil
	}
	if !res.Payload.Enabled {
		return ErrDomainDisabled
	}
	return nil
}

// AllowCreate rejects creating one more account when the *actual* number of
// accounts in the domain would exceed the licensed max_accounts.
func (g *Guard) AllowCreate(ctx context.Context, domain string) error {
	n, err := g.Store.CountDomainAccounts(ctx, domain)
	if err != nil {
		return ErrDomainQuotaCheck
	}
	return g.checkActual(ctx, domain, n, n+1)
}

// AllowQuotaGrant validates a quota grant / resize against the domain license.
//
// Quotas of child admins are part of the higher admin's quota: they never add
// domain capacity on their own. Only the *topmost* finite quotas in each branch
// (no finite quota anywhere above) commit seats against max_accounts, together
// with accounts that live under unlimited branches. Nested quota changes leave
// the domain exposure unchanged and are governed by the parent admin's free
// room only.
//
// existingID == 0 means a brand-new account with [parentID] and [newQuota] is
// about to be created; otherwise the quota of [existingID] is replaced.
func (g *Guard) AllowQuotaGrant(ctx context.Context, domain string, existingID uint64, newQuota *int, parentID *uint64) error {
	rows, err := g.Store.ListDomainAccountNodes(ctx, domain)
	if err != nil {
		return ErrDomainQuotaCheck
	}
	nodes := tree(rows)
	base := exposure(nodes)

	var after int
	if existingID == 0 {
		added := node{}
		if parentID != nil {
			added.owner = *parentID
			added.hasOwner = true
		}
		if newQuota != nil {
			added.quota = *newQuota
			added.hasQuota = true
		}
		after = exposure(append(append([]node(nil), nodes...), added))
	} else {
		changed := false
		for i := range nodes {
			if nodes[i].id == existingID {
				nodes[i].hasQuota = newQuota != nil
				if newQuota != nil {
					nodes[i].quota = *newQuota
				}
				changed = true
				break
			}
		}
		if !changed {
			// Target is not in this domain — nothing to guard.
			return nil
		}
		after = exposure(nodes)
	}
	return g.checkReserved(ctx, domain, base, after)
}

type node struct {
	id       uint64
	owner    uint64
	hasOwner bool
	quota    int
	hasQuota bool
}

func tree(rows []store.AccountNode) []node {
	out := make([]node, 0, len(rows))
	for _, r := range rows {
		n := node{id: r.ID}
		if r.Owner.Valid {
			n.owner = uint64(r.Owner.Int64)
			n.hasOwner = true
		}
		if r.Quota.Valid {
			n.quota = int(r.Quota.Int64)
			n.hasQuota = true
		}
		out = append(out, n)
	}
	return out
}

// exposure returns the domain-wide committed seats:
//   - each topmost finite quota contributes 1 + quota (the admin itself plus the
//     subscriber seats it may create below);
//   - accounts living outside any finite quota (unlimited branches) contribute 1;
//   - nested admins under a finite ancestor contribute nothing — their quotas
//     are already inside that ancestor's quota and are NOT additive.
func exposure(nodes []node) int {
	idx := make(map[uint64]int, len(nodes))
	for i := range nodes {
		idx[nodes[i].id] = i
	}
	memo := make(map[int]bool, len(nodes))
	var underFinite func(i int) bool
	underFinite = func(i int) bool {
		if v, ok := memo[i]; ok {
			return v
		}
		n := nodes[i]
		if !n.hasOwner {
			memo[i] = false
			return false
		}
		p, ok := idx[n.owner]
		if !ok {
			// Owner lives outside this snapshot (edge case) — treat as unbounded.
			memo[i] = false
			return false
		}
		pn := nodes[p]
		res := pn.hasQuota || underFinite(p)
		memo[i] = res
		return res
	}
	total := 0
	for i := range nodes {
		if underFinite(i) {
			continue
		}
		if nodes[i].hasQuota {
			total += 1 + nodes[i].quota
		} else {
			total++
		}
	}
	return total
}

func (g *Guard) checkActual(ctx context.Context, domain string, current, projected int) error {
	res, err := g.fetchCached(ctx, domain)
	if err != nil {
		return ErrDomainQuotaCheck
	}
	if !res.Managed {
		return nil
	}
	if !res.Payload.Enabled {
		return ErrDomainDisabled
	}
	if res.Payload.MaxAccounts >= 1 && projected > res.Payload.MaxAccounts {
		return &AccountLimitError{Domain: domain, MaxAccounts: res.Payload.MaxAccounts, Current: current, Projected: projected}
	}
	return nil
}

func (g *Guard) checkReserved(ctx context.Context, domain string, base, after int) error {
	res, err := g.fetchCached(ctx, domain)
	if err != nil {
		return ErrDomainQuotaCheck
	}
	if !res.Managed {
		return nil
	}
	if !res.Payload.Enabled {
		return ErrDomainDisabled
	}
	// Only reject when this very operation would raise committed capacity past
	// the license; a pre-existing overcommit (operator numbers) must not freeze
	// nested admins that don't change the exposure.
	if after > base && res.Payload.MaxAccounts >= 1 && after > res.Payload.MaxAccounts {
		return &AccountLimitError{Domain: domain, MaxAccounts: res.Payload.MaxAccounts, Current: base, Projected: after}
	}
	return nil
}

// fetchCached: account-quota кэшируется на 1 час (обновление раз в час).
func (g *Guard) fetchCached(ctx context.Context, domain string) (dnsquota.Result, error) {
	now := time.Now()
	g.mu.RLock()
	e, ok := g.cache[domain]
	g.mu.RUnlock()
	if ok && now.Before(e.until) {
		return e.res, nil
	}

	var res dnsquota.Result
	var err error
	if g.DNS == nil {
		err = errors.New("dns quota client not configured")
	} else {
		res, err = g.DNS.Fetch(ctx, domain)
	}
	if err != nil {
		if g.Log != nil {
			g.Log.Printf(
				"domaincap: quota check failed for %s: %v — fallback max_accounts=%d",
				domain, err, FallbackMaxAccounts,
			)
		}
		res = fallbackQuota()
	}
	g.mu.Lock()
	if g.cache == nil {
		g.cache = make(map[string]quotaCacheEntry)
	}
	g.cache[domain] = quotaCacheEntry{res: res, until: time.Now().Add(quotaCacheTTL)}
	g.mu.Unlock()
	return res, nil
}
