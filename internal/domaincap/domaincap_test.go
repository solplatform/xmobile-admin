package domaincap

import (
	"context"
	"errors"
	"testing"

	"github.com/xrpchange/xmobile-admin/internal/dnsquota"
)

func TestExposureNestedIsNotAdditive(t *testing.T) {
	// One finite root (quota 100) with nested admins (10 and 3): their quotas
	// are part of the root's quota and must NOT be added again.
	nodes := []node{
		{id: 1, hasOwner: false, quota: 100, hasQuota: true},
		{id: 2, owner: 1, hasOwner: true, quota: 10, hasQuota: true},
		{id: 3, owner: 2, hasOwner: true, quota: 3, hasQuota: true},
		{id: 4, owner: 1, hasOwner: true}, // subscriber (null quota) under finite root
	}
	want := 1 + 100 // topmost finite admin itself + its quota
	if got := exposure(nodes); got != want {
		t.Fatalf("exposure = %d, want %d (nested quotas double-counted?)", got, want)
	}

	// Adding another nested admin with a big quota changes nothing at domain level.
	withExtra := append(append([]node(nil), nodes...), node{id: 5, owner: 2, hasOwner: true, quota: 200, hasQuota: true})
	if got := exposure(withExtra); got != want {
		t.Fatalf("exposure after nested grant = %d, want unchanged %d", got, want)
	}
}

func TestExposureTopmostBlocksUnderUnlimitedRoot(t *testing.T) {
	// Unlimited root: its seat is unbounded (+1); each topmost finite child
	// commits (1 + quota); a null-quota child stays an unbounded account (+1).
	nodes := []node{
		{id: 1, hasOwner: false},                                     // unlimited root
		{id: 2, owner: 1, hasOwner: true, quota: 40, hasQuota: true}, // topmost block
		{id: 3, owner: 1, hasOwner: true, quota: 30, hasQuota: true}, // topmost block
		{id: 4, owner: 1, hasOwner: true},                            // unbounded child admin
	}
	want := 1 + (1 + 40) + (1 + 30) + 1
	if got := exposure(nodes); got != want {
		t.Fatalf("exposure = %d, want %d", got, want)
	}
}

func TestExposureRaiseTopmostOnly(t *testing.T) {
	root := node{id: 1, hasOwner: false}
	block := node{id: 2, owner: 1, hasOwner: true, quota: 10, hasQuota: true}
	nodes := []node{root, block}
	if got := exposure(nodes); got != 12 { // root 1 + block (1+10)
		t.Fatalf("base exposure = %d, want 12", got)
	}
	// Raising the topmost finite block 10 -> 25 raises domain exposure.
	raised := []node{root, {id: 2, owner: 1, hasOwner: true, quota: 25, hasQuota: true}}
	if got := exposure(raised); got != 27 {
		t.Fatalf("raised exposure = %d, want 27", got)
	}
	// A finite child of a *finite* admin stays nested (no domain add).
	nested := append([]node(nil), nodes...)
	nested = append(nested, node{id: 3, owner: 2, hasOwner: true, quota: 8, hasQuota: true})
	if got := exposure(nested); got != 12 {
		t.Fatalf("nested under finite exposure = %d, want unchanged 12", got)
	}
}

func TestFallbackLimitWhenCatalogUnavailable(t *testing.T) {
	// Empty DNS client (no BaseURL/AccessHash) simulates non-catalog nodes.
	g := &Guard{DNS: &dnsquota.Client{}}
	ctx := context.Background()

	res, err := g.fetchCached(ctx, "sip.solplatform.pro")
	if err != nil {
		t.Fatalf("fetchCached returned error: %v", err)
	}
	if !res.Managed || !res.Payload.Enabled || res.Payload.MaxAccounts != FallbackMaxAccounts {
		t.Fatalf("fallback result = %+v, want managed/enabled/%d", res, FallbackMaxAccounts)
	}
	if err := g.AllowList(ctx, "sip.solplatform.pro"); err != nil {
		t.Fatalf("AllowList returned error: %v", err)
	}
	if err := g.checkActual(ctx, "sip.solplatform.pro", FallbackMaxAccounts-1, FallbackMaxAccounts); err != nil {
		t.Fatalf("checkActual at fallback limit failed: %v", err)
	}
	var limitErr *AccountLimitError
	err = g.checkActual(ctx, "sip.solplatform.pro", FallbackMaxAccounts, FallbackMaxAccounts+1)
	if !errors.As(err, &limitErr) || limitErr.MaxAccounts != FallbackMaxAccounts {
		t.Fatalf("checkActual over fallback = %v, want AccountLimitError(%d)", err, FallbackMaxAccounts)
	}
	err = g.checkReserved(ctx, "sip.solplatform.pro", FallbackMaxAccounts-1, FallbackMaxAccounts+1)
	if !errors.As(err, &limitErr) || limitErr.MaxAccounts != FallbackMaxAccounts {
		t.Fatalf("checkReserved over fallback = %v, want AccountLimitError(%d)", err, FallbackMaxAccounts)
	}
}

func TestFallbackLimitWhenDNSNil(t *testing.T) {
	g := &Guard{}
	if err := g.AllowList(context.Background(), "example.com"); err != nil {
		t.Fatalf("AllowList with nil DNS returned error: %v", err)
	}
	res, err := g.fetchCached(context.Background(), "example.com")
	if err != nil || res.Payload.MaxAccounts != FallbackMaxAccounts {
		t.Fatalf("fetchCached with nil DNS = %+v, %v; want fallback %d", res, err, FallbackMaxAccounts)
	}
}
