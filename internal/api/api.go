package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/xrpchange/xmobile-admin/internal/config"
	"github.com/xrpchange/xmobile-admin/internal/dnsquota"
	"github.com/xrpchange/xmobile-admin/internal/domaincap"
	"github.com/xrpchange/xmobile-admin/internal/geo"
	"github.com/xrpchange/xmobile-admin/internal/ha1"
	"github.com/xrpchange/xmobile-admin/internal/store"
)

type Server struct {
	Store  *store.Store
	Config config.Config
	Log    *log.Logger
	Cap    *domaincap.Guard
	Geo    *geo.Manager
	Promo  *PromoStats
	Clicks *ClickRecord
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", s.handleHealth)
	mux.HandleFunc("GET /v1/admin/myip", s.handleMyIP)
	mux.HandleFunc("GET /v1/admin/geo", s.handleGeo)
	mux.HandleFunc("GET /v1/admin/geo/list", s.handleGeoList)
	mux.HandleFunc("POST /v1/admin/geo/update", s.auth(s.handleGeoUpdate))
	mux.HandleFunc("GET /v1/admin/geo/countries", s.handleGeoCountries)
	mux.HandleFunc("GET /v1/admin/geo/regions", s.handleGeoRegions)
	mux.HandleFunc("GET /v1/admin/geo/cities", s.handleGeoCities)
	mux.HandleFunc("GET /v1/admin/promo/request", s.handlePromoRequest)
	mux.HandleFunc("GET /v1/admin/promo/click", s.handlePromoClick)
	mux.HandleFunc("GET /v1/admin/promo/dump", s.handlePromoDump)
	mux.HandleFunc("GET /v1/admin/promo/clicks/dump", s.handlePromoClicksDump)
	mux.HandleFunc("GET /v1/admin/promo-stats", s.auth(s.handlePromoStatsProxy))
	mux.HandleFunc("POST /v1/admin/login", s.handleLogin)
	mux.HandleFunc("POST /v1/admin/logout", s.auth(s.handleLogout))
	mux.HandleFunc("GET /v1/admin/me", s.auth(s.handleMe))
	mux.HandleFunc("GET /v1/admin/branch", s.auth(s.handleListBranch))
	mux.HandleFunc("GET /v1/admin/children", s.auth(s.handleListChildren))
	mux.HandleFunc("POST /v1/admin/subscribers", s.auth(s.handleCreateSubscriber))
	mux.HandleFunc("PATCH /v1/admin/subscribers/{id}", s.auth(s.handlePatchSubscriber))
	mux.HandleFunc("DELETE /v1/admin/subscribers/{id}", s.auth(s.handleDeleteInBranch))
	mux.HandleFunc("POST /v1/admin/admins", s.auth(s.handleCreateAdmin))
	mux.HandleFunc("PATCH /v1/admin/admins/{id}", s.auth(s.handlePatchAdmin))
	mux.HandleFunc("DELETE /v1/admin/admins/{id}", s.auth(s.handleDeleteInBranch))
	mux.HandleFunc("GET /internal/firebase-key", s.internalOnly(s.handleFirebaseKeyProxy))
	return s.withCORS(mux)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"time": time.Now().UTC().Format(time.RFC3339),
	})
}

// handleMyIP returns the client's IP address from the request.
// GET /v1/admin/myip → {"ip":"195.46.191.38"}
func (s *Server) handleMyIP(w http.ResponseWriter, r *http.Request) {
	ip := remoteIP(r)
	writeJSON(w, http.StatusOK, map[string]string{"ip": ip})
}

// handleGeo returns geolocation for the given IP.
// GET /v1/admin/geo?ip=195.46.191.38 → {"country":"Russia","region":"Samara Oblast","city":"Tolyatti"}
func (s *Server) handleGeo(w http.ResponseWriter, r *http.Request) {
	ipStr := strings.TrimSpace(r.URL.Query().Get("ip"))
	if ipStr == "" {
		writeErr(w, http.StatusBadRequest, "ip parameter required")
		return
	}

	ip := net.ParseIP(ipStr)
	if ip == nil {
		writeErr(w, http.StatusBadRequest, "invalid IP address")
		return
	}

	if s.Geo == nil {
		writeErr(w, http.StatusServiceUnavailable, "geo database not loaded")
		return
	}

	result := s.Geo.GetGeo(ip)
	writeJSON(w, http.StatusOK, result)
}

// handleGeoList returns the full geo hierarchy (countries → regions → cities).
// GET /v1/admin/geo/list → {"countries":[{"country":"RU","regions":[{"region":"Samara Oblast","cities":["Tolyatti",...]}]}]}
func (s *Server) handleGeoList(w http.ResponseWriter, r *http.Request) {
	if s.Geo == nil {
		writeErr(w, http.StatusServiceUnavailable, "geo database not loaded")
		return
	}

	hierarchy, err := s.Geo.GetHierarchy()
	if err != nil {
		s.Log.Printf("geo list: %v", err)
		writeErr(w, http.StatusInternalServerError, "geo list failed")
		return
	}

	writeJSON(w, http.StatusOK, hierarchy)
}

// handleGeoUpdate downloads and rebuilds the Sypex Geo database.
// POST /v1/admin/geo/update → {"ok": true, "message": "updated", "countries": 250, "regions": 5000, "cities": 150000}
func (s *Server) handleGeoUpdate(w http.ResponseWriter, r *http.Request, actor store.Account, _ string) {
	if s.Geo == nil {
		writeErr(w, http.StatusServiceUnavailable, "geo database not loaded")
		return
	}

	cityURL := s.Config.SxGeoCityURL
	infoURL := s.Config.SxGeoInfoURL
	targetDir := s.Config.GeoUpdateDir

	if err := s.Geo.UpdateGeo(cityURL, infoURL, targetDir); err != nil {
		s.Log.Printf("geo-update: %v", err)
		writeErr(w, http.StatusInternalServerError, "geo update failed: "+err.Error())
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"message": "geo database updated successfully",
	})
}

// handleGeoCountries returns a list of all countries.
// GET /v1/admin/geo/countries → {"countries":[{"country_id":1,"country":"RU"},...]}
func (s *Server) handleGeoCountries(w http.ResponseWriter, r *http.Request) {
	if s.Geo == nil {
		writeErr(w, http.StatusServiceUnavailable, "geo database not loaded")
		return
	}
	countries, err := s.Geo.GetCountries()
	if err != nil {
		s.Log.Printf("geo countries: %v", err)
		writeErr(w, http.StatusInternalServerError, "geo countries failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"countries": countries})
}

// handleGeoRegions returns a list of regions for the given country.
// GET /v1/admin/geo/regions?country=RU → {"regions":[{"region_id":1,"region":"Samara Oblast"},...]}
// GET /v1/admin/geo/regions?country_id=185 → {"regions":[{"region_id":1,"region":"Samara Oblast"},...]}
func (s *Server) handleGeoRegions(w http.ResponseWriter, r *http.Request) {
	if s.Geo == nil {
		writeErr(w, http.StatusServiceUnavailable, "geo database not loaded")
		return
	}
	countryIDStr := strings.TrimSpace(r.URL.Query().Get("country_id"))
	if countryIDStr != "" {
		countryID, err := strconv.Atoi(countryIDStr)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid country_id")
			return
		}
		regions, err := s.Geo.GetRegionsByID(countryID)
		if err != nil {
			s.Log.Printf("geo regions by id: %v", err)
			writeErr(w, http.StatusInternalServerError, "geo regions failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"regions": regions})
		return
	}
	country := strings.TrimSpace(r.URL.Query().Get("country"))
	if country == "" {
		writeErr(w, http.StatusBadRequest, "country or country_id parameter required")
		return
	}
	regions, err := s.Geo.GetRegions(country)
	if err != nil {
		s.Log.Printf("geo regions: %v", err)
		writeErr(w, http.StatusInternalServerError, "geo regions failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"regions": regions})
}

// handleGeoCities returns a list of cities for the given country and region.
// GET /v1/admin/geo/cities?country=RU&region=Samara+Oblast → {"cities":[{"city_id":1,"city":"Samara"},...]}
// GET /v1/admin/geo/cities?region_id=499068 → {"cities":[{"city_id":1,"city":"Samara"},...]}
func (s *Server) handleGeoCities(w http.ResponseWriter, r *http.Request) {
	if s.Geo == nil {
		writeErr(w, http.StatusServiceUnavailable, "geo database not loaded")
		return
	}
	regionIDStr := strings.TrimSpace(r.URL.Query().Get("region_id"))
	if regionIDStr != "" {
		regionID, err := strconv.Atoi(regionIDStr)
		if err != nil {
			writeErr(w, http.StatusBadRequest, "invalid region_id")
			return
		}
		cities, err := s.Geo.GetCitiesByRegionID(regionID)
		if err != nil {
			s.Log.Printf("geo cities by region id: %v", err)
			writeErr(w, http.StatusInternalServerError, "geo cities failed")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"cities": cities})
		return
	}
	country := strings.TrimSpace(r.URL.Query().Get("country"))
	region := strings.TrimSpace(r.URL.Query().Get("region"))
	if country == "" || region == "" {
		writeErr(w, http.StatusBadRequest, "country and region parameters required")
		return
	}
	cities, err := s.Geo.GetCities(country, region)
	if err != nil {
		s.Log.Printf("geo cities: %v", err)
		writeErr(w, http.StatusInternalServerError, "geo cities failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"cities": cities})
}

type loginReq struct {
	Domain   string `json:"domain"`
	Login    string `json:"login"`
	Password string `json:"password"`
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req loginReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Domain = strings.TrimSpace(strings.ToLower(req.Domain))
	req.Login = strings.TrimSpace(req.Login)
	if req.Domain == "" || req.Login == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "domain, login, password required")
		return
	}
	ctx := r.Context()
	acc, err := s.Store.GetByLoginDomain(ctx, req.Login, req.Domain)
	if err != nil {
		writeErr(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	if acc.Role != store.RoleAdmin || !acc.Activated {
		writeErr(w, http.StatusForbidden, "not an admin")
		return
	}
	if !ha1.Verify(acc.Login, acc.Domain, req.Password, acc.Password, acc.Algorithm) {
		writeErr(w, http.StatusUnauthorized, "invalid credentials")
		return
	}
	ttl := time.Duration(s.Config.SessionTTLHours) * time.Hour
	token, exp, err := s.Store.CreateSession(ctx, acc.ID, ttl)
	if err != nil {
		s.Log.Printf("session: %v", err)
		writeErr(w, http.StatusInternalServerError, "session failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":      token,
		"expires_at": exp.UTC().Format(time.RFC3339),
		"me":         s.accountJSONWithUsage(ctx, acc),
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request, _ store.Account, token string) {
	_ = s.Store.DeleteSession(r.Context(), token)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, actor store.Account, _ string) {
	writeJSON(w, http.StatusOK, map[string]any{"me": s.accountJSONWithUsage(r.Context(), actor)})
}

func (s *Server) handleListBranch(w http.ResponseWriter, r *http.Request, actor store.Account, _ string) {
	if err := s.cap().AllowList(r.Context(), actor.Domain); err != nil {
		// Compromised / disabled: empty list (do not advertise the guard).
		writeJSON(w, http.StatusOK, map[string]any{"accounts": []any{}})
		return
	}
	list, err := s.Store.ListBranch(r.Context(), actor.ID)
	if err != nil {
		s.Log.Printf("branch: %v", err)
		writeErr(w, http.StatusInternalServerError, "list failed")
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, a := range list {
		out = append(out, accountJSON(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"accounts": out})
}

// handleListChildren returns direct children of parent_id (default: actor).
// Tree UI: one level at a time (no search/pagination).
func (s *Server) handleListChildren(w http.ResponseWriter, r *http.Request, actor store.Account, _ string) {
	if err := s.cap().AllowList(r.Context(), actor.Domain); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"parent_id": actor.ID,
			"accounts":  []any{},
		})
		return
	}
	parentID := actor.ID
	if q := strings.TrimSpace(r.URL.Query().Get("parent_id")); q != "" {
		id, err := parseID(q)
		if err != nil {
			writeErrCode(w, http.StatusBadRequest, "invalid_parent_id")
			return
		}
		parentID = id
	}
	list, err := s.Store.ListChildren(r.Context(), actor.ID, parentID)
	if errors.Is(err, store.ErrForbidden) {
		writeErrCode(w, http.StatusForbidden, "forbidden")
		return
	}
	if err != nil {
		s.Log.Printf("children: %v", err)
		writeErr(w, http.StatusInternalServerError, "list failed")
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, row := range list {
		m := accountJSON(row.Account)
		m["child_count"] = row.ChildCount
		m["subscriber_count"] = row.SubscriberCount
		m["allocated_subscriber_quota"] = row.AllocatedSubscriberQuota
		out = append(out, m)
	}
	parentUsed, _ := s.Store.CountDescendants(r.Context(), parentID)
	parentAllocated, _ := s.Store.SumDirectAdminQuotas(r.Context(), parentID)
	writeJSON(w, http.StatusOK, map[string]any{
		"parent_id":                         parentID,
		"parent_subscriber_count":           parentUsed,
		"parent_allocated_subscriber_quota": parentAllocated,
		"accounts":                          out,
	})
}

func (s *Server) cap() *domaincap.Guard {
	if s.Cap != nil {
		return s.Cap
	}
	return &domaincap.Guard{Store: s.Store, Log: s.Log, DNS: &dnsquota.Client{
		BaseURL:    s.Config.DNSURL,
		AccessHash: s.Config.DNSAccessHash,
	}}
}

type createSubscriberReq struct {
	Login    string `json:"login"`
	Password string `json:"password"`
	Domain   string `json:"domain"`   // optional; default actor.domain
	OwnerID  uint64 `json:"owner_id"` // optional; default actor; must be admin in actor branch
	Comment  string `json:"comment"`  // optional note for admins
}

func (s *Server) handleCreateSubscriber(w http.ResponseWriter, r *http.Request, actor store.Account, _ string) {
	var req createSubscriberReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Login = strings.TrimSpace(req.Login)
	domain := strings.TrimSpace(strings.ToLower(req.Domain))
	if domain == "" {
		domain = actor.Domain
	}
	if domain != actor.Domain {
		writeErr(w, http.StatusForbidden, "domain must match admin domain")
		return
	}
	if req.Login == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "login and password required")
		return
	}
	comment, okComment := normalizeComment(req.Comment)
	if !okComment {
		writeErr(w, http.StatusBadRequest, "comment too long")
		return
	}
	ctx := r.Context()
	owner, err := s.resolveCreateOwner(ctx, actor, req.OwnerID)
	if err != nil {
		writeCreateOwnerErr(w, err)
		return
	}
	if err := s.cap().AllowCreate(ctx, domain); err != nil {
		writeDomainCapErr(w, err)
		return
	}
	if err := s.ensureParentQuotaRoom(ctx, owner, 1, 0); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}
	hash, err := ha1.DigestHA1(req.Login, domain, req.Password, "MD5")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.Store.CreateAccount(ctx, store.CreateAccountInput{
		Domain:       domain,
		Login:        req.Login,
		PasswordHash: hash,
		Algorithm:    "MD5",
		Role:         store.RoleSubscriber,
		OwnerID:      owner.ID,
		Comment:      comment,
		Activated:    true,
	})
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "login already exists")
		return
	}
	if err != nil {
		s.Log.Printf("create subscriber: %v", err)
		writeErr(w, http.StatusInternalServerError, "create failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"account": accountJSON(created)})
}

type createAdminReq struct {
	Login               string `json:"login"`
	Password            string `json:"password"`
	Domain              string `json:"domain"`
	OwnerID             uint64 `json:"owner_id"` // optional; default actor; must be admin in actor branch
	CanCreateAdmins     bool   `json:"can_create_admins"`
	CanGrantAdminCreate bool   `json:"can_grant_admin_create"`
	SubscriberQuota     *int   `json:"subscriber_quota"`
	Comment             string `json:"comment"`
}

func (s *Server) handleCreateAdmin(w http.ResponseWriter, r *http.Request, actor store.Account, _ string) {
	if !actor.CanCreateAdmins {
		writeErr(w, http.StatusForbidden, "cannot create admins")
		return
	}
	var req createAdminReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	req.Login = strings.TrimSpace(req.Login)
	domain := strings.TrimSpace(strings.ToLower(req.Domain))
	if domain == "" {
		domain = actor.Domain
	}
	if domain != actor.Domain {
		writeErr(w, http.StatusForbidden, "domain must match admin domain")
		return
	}
	if req.Login == "" || req.Password == "" {
		writeErr(w, http.StatusBadRequest, "login and password required")
		return
	}
	// Leaf admin (no further admins): enough that actor.CanCreateAdmins.
	// Delegating can_create_admins / can_grant_admin_create needs CanGrantAdminCreate.
	if req.CanCreateAdmins && !actor.CanGrantAdminCreate {
		writeErr(w, http.StatusForbidden, "cannot grant can_create_admins without can_grant_admin_create")
		return
	}
	if req.CanGrantAdminCreate && !actor.CanGrantAdminCreate {
		writeErr(w, http.StatusForbidden, "cannot grant can_grant_admin_create")
		return
	}
	if req.CanGrantAdminCreate && !req.CanCreateAdmins {
		writeErr(w, http.StatusBadRequest, "can_grant_admin_create requires can_create_admins")
		return
	}
	comment, okComment := normalizeComment(req.Comment)
	if !okComment {
		writeErr(w, http.StatusBadRequest, "comment too long")
		return
	}
	childQuota := 0
	var grantQuota *int
	if req.SubscriberQuota != nil {
		if *req.SubscriberQuota < 0 {
			writeErr(w, http.StatusBadRequest, "subscriber_quota must be >= 0")
			return
		}
		childQuota = *req.SubscriberQuota
		grantQuota = &childQuota
	} else if actor.SubscriberQuota.Valid {
		// Omitting subscriber_quota means unlimited — only unlimited actors may grant that.
		writeErrCode(w, http.StatusForbidden, "unlimited_quota_forbidden")
		return
	}
	ctx := r.Context()
	owner, err := s.resolveCreateOwner(ctx, actor, req.OwnerID)
	if err != nil {
		writeCreateOwnerErr(w, err)
		return
	}
	// Actual account creation is bounded by the license; the quota granted to
	// this admin commits domain capacity only when it becomes a topmost
	// (non-nested) quota — nested quotas are part of the higher admin's quota.
	if err := s.cap().AllowCreate(ctx, domain); err != nil {
		writeDomainCapErr(w, err)
		return
	}
	ownerID := owner.ID
	if err := s.cap().AllowQuotaGrant(ctx, domain, 0, grantQuota, &ownerID); err != nil {
		writeDomainCapErr(w, err)
		return
	}
	if err := s.ensureParentQuotaRoom(ctx, owner, 1, childQuota); err != nil {
		writeErr(w, http.StatusConflict, err.Error())
		return
	}

	hash, err := ha1.DigestHA1(req.Login, domain, req.Password, "MD5")
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	created, err := s.Store.CreateAccount(ctx, store.CreateAccountInput{
		Domain:              domain,
		Login:               req.Login,
		PasswordHash:        hash,
		Algorithm:           "MD5",
		Role:                store.RoleAdmin,
		OwnerID:             owner.ID,
		CanCreateAdmins:     req.CanCreateAdmins,
		CanGrantAdminCreate: req.CanGrantAdminCreate,
		SubscriberQuota:     req.SubscriberQuota,
		Comment:             comment,
		Activated:           true,
	})
	if errors.Is(err, store.ErrConflict) {
		writeErr(w, http.StatusConflict, "login already exists")
		return
	}
	if err != nil {
		s.Log.Printf("create admin: %v", err)
		writeErr(w, http.StatusInternalServerError, "create failed")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"account": accountJSON(created)})
}

type patchSubscriberReq struct {
	Activated *bool   `json:"activated"`
	Password  *string `json:"password"`
	Comment   *string `json:"comment"`
}

func (s *Server) handlePatchSubscriber(w http.ResponseWriter, r *http.Request, actor store.Account, _ string) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	ctx := r.Context()
	if id == actor.ID {
		writeErr(w, http.StatusForbidden, "cannot patch self via this endpoint")
		return
	}
	ok, err := s.Store.InBranch(ctx, actor.ID, id)
	if err != nil || !ok {
		writeErr(w, http.StatusForbidden, "outside your branch")
		return
	}
	target, err := s.Store.GetByID(ctx, id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if target.Role != store.RoleSubscriber {
		writeErr(w, http.StatusBadRequest, "target is not a subscriber")
		return
	}
	var req patchSubscriberReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	in := store.PatchAdminInput{Activated: req.Activated}
	if req.Comment != nil {
		c, ok := normalizeComment(*req.Comment)
		if !ok {
			writeErr(w, http.StatusBadRequest, "comment too long")
			return
		}
		in.Comment = &c
	}
	if req.Password != nil && *req.Password != "" {
		hash, err := ha1.DigestHA1(target.Login, target.Domain, *req.Password, "MD5")
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		in.PasswordHash = &hash
		algo := "MD5"
		in.Algorithm = &algo
	}
	updated, err := s.Store.PatchAccount(ctx, id, in)
	if err != nil {
		s.Log.Printf("patch subscriber: %v", err)
		writeErr(w, http.StatusInternalServerError, "patch failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": accountJSON(updated)})
}

type patchAdminReq struct {
	CanCreateAdmins     *bool   `json:"can_create_admins"`
	CanGrantAdminCreate *bool   `json:"can_grant_admin_create"`
	SubscriberQuota     *int    `json:"subscriber_quota"`
	ClearQuota          bool    `json:"clear_quota"`
	Comment             *string `json:"comment"`
	Activated           *bool   `json:"activated"`
	Password            *string `json:"password"`
	DemoteToSubscriber  bool    `json:"demote_to_subscriber"`
}

func (s *Server) handlePatchAdmin(w http.ResponseWriter, r *http.Request, actor store.Account, _ string) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	ctx := r.Context()
	if id == actor.ID {
		writeErr(w, http.StatusForbidden, "cannot patch self via this endpoint")
		return
	}
	ok, err := s.Store.InBranch(ctx, actor.ID, id)
	if err != nil || !ok {
		writeErr(w, http.StatusForbidden, "outside your branch")
		return
	}
	target, err := s.Store.GetByID(ctx, id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	var req patchAdminReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid json")
		return
	}
	if target.Role != store.RoleAdmin {
		writeErr(w, http.StatusBadRequest, "target is not an admin")
		return
	}
	if req.CanCreateAdmins != nil && *req.CanCreateAdmins && !actor.CanGrantAdminCreate {
		writeErr(w, http.StatusForbidden, "cannot grant can_create_admins")
		return
	}
	if req.CanGrantAdminCreate != nil && *req.CanGrantAdminCreate && !actor.CanGrantAdminCreate {
		writeErr(w, http.StatusForbidden, "cannot grant can_grant_admin_create")
		return
	}
	in := store.PatchAdminInput{
		CanCreateAdmins:     req.CanCreateAdmins,
		CanGrantAdminCreate: req.CanGrantAdminCreate,
		Activated:           req.Activated,
		DemoteToSubscriber:  req.DemoteToSubscriber,
	}
	if req.Comment != nil {
		c, ok := normalizeComment(*req.Comment)
		if !ok {
			writeErr(w, http.StatusBadRequest, "comment too long")
			return
		}
		in.Comment = &c
	}
	if req.ClearQuota {
		if actor.SubscriberQuota.Valid {
			writeErrCode(w, http.StatusForbidden, "unlimited_quota_forbidden")
			return
		}
		var nilQuota *int
		in.SubscriberQuota = &nilQuota
	} else if req.SubscriberQuota != nil {
		if *req.SubscriberQuota < 0 {
			writeErr(w, http.StatusBadRequest, "subscriber_quota must be >= 0")
			return
		}
		q := req.SubscriberQuota
		in.SubscriberQuota = &q
		if err := s.ensureQuotaGrantAgainstOwner(ctx, target, *req.SubscriberQuota); err != nil {
			writeErr(w, http.StatusConflict, err.Error())
			return
		}
		// Domain license guard: only quota growth that escapes a finite ancestor
		// matters (nested quotas stay inside the higher admin's quota).
		if err := s.cap().AllowQuotaGrant(ctx, target.Domain, target.ID, req.SubscriberQuota, nil); err != nil {
			writeDomainCapErr(w, err)
			return
		}
	}
	if req.Password != nil && *req.Password != "" {
		hash, err := ha1.DigestHA1(target.Login, target.Domain, *req.Password, "MD5")
		if err != nil {
			writeErr(w, http.StatusBadRequest, err.Error())
			return
		}
		in.PasswordHash = &hash
		algo := "MD5"
		in.Algorithm = &algo
	}
	updated, err := s.Store.PatchAccount(ctx, id, in)
	if err != nil {
		s.Log.Printf("patch: %v", err)
		writeErr(w, http.StatusInternalServerError, "patch failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"account": accountJSON(updated)})
}

func (s *Server) handleDeleteInBranch(w http.ResponseWriter, r *http.Request, actor store.Account, _ string) {
	id, err := parseID(r.PathValue("id"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, "invalid id")
		return
	}
	ctx := r.Context()
	if id == actor.ID {
		writeErr(w, http.StatusForbidden, "cannot delete self")
		return
	}
	ok, err := s.Store.InBranch(ctx, actor.ID, id)
	if err != nil || !ok {
		writeErr(w, http.StatusForbidden, "outside your branch")
		return
	}
	// Must be a proper descendant, not only “in branch” including self (already excluded).
	target, err := s.Store.GetByID(ctx, id)
	if err != nil {
		writeErr(w, http.StatusNotFound, "not found")
		return
	}
	if !target.OwnerID.Valid {
		writeErr(w, http.StatusForbidden, "cannot delete root")
		return
	}
	if err := s.Store.SoftDelete(ctx, id); err != nil {
		writeErr(w, http.StatusInternalServerError, "delete failed")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

type authed func(http.ResponseWriter, *http.Request, store.Account, string)

func (s *Server) auth(next authed) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token := bearerToken(r)
		acc, err := s.Store.AccountByToken(r.Context(), token)
		if err != nil {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		if err := s.Store.RequireAdmin(acc); err != nil {
			writeErr(w, http.StatusForbidden, "not an admin")
			return
		}
		next(w, r, acc, token)
	}
}

func bearerToken(r *http.Request) string {
	h := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return strings.TrimSpace(r.Header.Get("X-Admin-Token"))
}

const maxCommentRunes = 512

// normalizeComment trims; empty OK. ok=false if longer than maxCommentRunes.
func normalizeComment(raw string) (string, bool) {
	c := strings.TrimSpace(raw)
	if utf8.RuneCountInString(c) > maxCommentRunes {
		return "", false
	}
	return c, true
}

func accountJSON(a store.Account) map[string]any {
	m := map[string]any{
		"id":                     a.ID,
		"domain":                 a.Domain,
		"login":                  a.Login,
		"identity":               store.FormatIdentity(a),
		"role":                   string(a.Role),
		"can_create_admins":      a.CanCreateAdmins,
		"can_grant_admin_create": a.CanGrantAdminCreate,
		"comment":                a.Comment,
		"activated":              a.Activated,
		"created_at":             a.CreatedAt.UTC().Format(time.RFC3339Nano),
		"updated_at":             a.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
	if a.OwnerID.Valid {
		m["owner_id"] = a.OwnerID.Int64
	} else {
		m["owner_id"] = nil
	}
	if a.SubscriberQuota.Valid {
		m["subscriber_quota"] = a.SubscriberQuota.Int64
	} else {
		m["subscriber_quota"] = nil
	}
	return m
}

func (s *Server) accountJSONWithUsage(ctx context.Context, a store.Account) map[string]any {
	m := accountJSON(a)
	n, err := s.Store.CountDescendants(ctx, a.ID)
	if err != nil {
		s.Log.Printf("subscriber_count for %d: %v", a.ID, err)
		m["subscriber_count"] = 0
	} else {
		m["subscriber_count"] = n
	}
	alloc, err := s.Store.SumDirectAdminQuotas(ctx, a.ID)
	if err != nil {
		s.Log.Printf("allocated_subscriber_quota for %d: %v", a.ID, err)
		m["allocated_subscriber_quota"] = 0
	} else {
		m["allocated_subscriber_quota"] = alloc
	}
	return m
}

func parseID(s string) (uint64, error) {
	return strconv.ParseUint(strings.TrimSpace(s), 10, 64)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// writeErrCode returns a stable machine code for client localization.
func writeErrCode(w http.ResponseWriter, code int, errCode string) {
	writeJSON(w, code, map[string]string{"error": errCode, "code": errCode})
}

func writeDomainCapErr(w http.ResponseWriter, err error) {
	var limitErr *domaincap.AccountLimitError
	if errors.As(err, &limitErr) {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error":        "domain_account_limit",
			"code":         "domain_account_limit",
			"domain":       limitErr.Domain,
			"max_accounts": limitErr.MaxAccounts,
			"current":      limitErr.Current,
			"projected":    limitErr.Projected,
		})
		return
	}
	switch {
	case errors.Is(err, domaincap.ErrDomainDisabled):
		writeErrCode(w, http.StatusForbidden, "domain_disabled")
	default:
		writeErrCode(w, http.StatusServiceUnavailable, "domain_quota_check_failed")
	}
}

// resolveCreateOwner returns the admin that will own the new account.
// ownerID 0 or actor.ID → actor. Otherwise must be an activated admin in actor's branch.
func (s *Server) resolveCreateOwner(ctx context.Context, actor store.Account, ownerID uint64) (store.Account, error) {
	if ownerID == 0 || ownerID == actor.ID {
		return actor, nil
	}
	ok, err := s.Store.InBranch(ctx, actor.ID, ownerID)
	if err != nil {
		return store.Account{}, err
	}
	if !ok {
		return store.Account{}, errOwnerOutsideBranch
	}
	owner, err := s.Store.GetByID(ctx, ownerID)
	if err != nil {
		return store.Account{}, err
	}
	if owner.Role != store.RoleAdmin || !owner.Activated {
		return store.Account{}, errOwnerNotAdmin
	}
	if owner.Domain != actor.Domain {
		return store.Account{}, errOwnerOutsideBranch
	}
	return owner, nil
}

var (
	errOwnerOutsideBranch = errors.New("owner outside your branch")
	errOwnerNotAdmin      = errors.New("owner must be an admin")
)

func writeCreateOwnerErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errOwnerOutsideBranch):
		writeErr(w, http.StatusForbidden, err.Error())
	case errors.Is(err, errOwnerNotAdmin):
		writeErr(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, store.ErrNotFound):
		writeErr(w, http.StatusNotFound, "owner not found")
	default:
		writeErr(w, http.StatusInternalServerError, "owner check failed")
	}
}

// ensureParentQuotaRoom checks actor.subscriber_quota room for creating accounts
// and/or granting childQuota capacity. newAccounts includes the new row itself
// (admin or subscriber). childQuota is capacity assigned to a new child admin.
// used = all descendants; allocated = unfilled remainder of direct child admin quotas.
func (s *Server) ensureParentQuotaRoom(ctx context.Context, actor store.Account, newAccounts, childQuota int) error {
	if !actor.SubscriberQuota.Valid {
		return nil
	}
	used, err := s.Store.CountDescendants(ctx, actor.ID)
	if err != nil {
		return errors.New("quota check failed")
	}
	allocated, err := s.Store.SumDirectAdminQuotas(ctx, actor.ID)
	if err != nil {
		return errors.New("quota check failed")
	}
	need := used + newAccounts + allocated + childQuota
	if need > int(actor.SubscriberQuota.Int64) {
		return errors.New("subscriber quota exceeded")
	}
	return nil
}

// ensureQuotaGrantAgainstOwner validates raising target's subscriber_quota against
// the direct owner's pool. used is recursive; descendants under target are excluded
// from used so newQuota is not double-counted with accounts already under target.
func (s *Server) ensureQuotaGrantAgainstOwner(ctx context.Context, target store.Account, newQuota int) error {
	if !target.OwnerID.Valid {
		// Domain root: only domain-wide AllowPromised applies.
		return nil
	}
	owner, err := s.Store.GetByID(ctx, uint64(target.OwnerID.Int64))
	if err != nil {
		return errors.New("quota check failed")
	}
	if !owner.SubscriberQuota.Valid {
		return nil
	}
	used, err := s.Store.CountDescendants(ctx, owner.ID)
	if err != nil {
		return errors.New("quota check failed")
	}
	underTarget, err := s.Store.CountDescendants(ctx, target.ID)
	if err != nil {
		return errors.New("quota check failed")
	}
	allocatedOthers, err := s.Store.SumDirectAdminQuotasExcept(ctx, owner.ID, target.ID)
	if err != nil {
		return errors.New("quota check failed")
	}
	// used includes target + everyone under target; subtract under-target so newQuota
	// replaces that capacity. target row itself stays in usedBase.
	usedBase := used - underTarget
	if usedBase+allocatedOthers+newQuota > int(owner.SubscriberQuota.Int64) {
		return errors.New("subscriber quota exceeded")
	}
	return nil
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if len(s.Config.CORSAllowOrigins) == 0 {
			// Lab default: reflect any Origin (tighten in production via CORS_ALLOW_ORIGINS).
			if origin != "" {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
			}
		} else {
			for _, o := range s.Config.CORSAllowOrigins {
				if o == "*" || o == origin {
					w.Header().Set("Access-Control-Allow-Origin", o)
					w.Header().Set("Vary", "Origin")
					break
				}
			}
		}
		w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Admin-Token")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// internalOnly wraps a handler with a check that the request comes from a
// trusted internal address (localhost or private RFC1918 ranges).
// This prevents external clients from reaching internal-only endpoints.
func (s *Server) internalOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ip := r.RemoteAddr
		if idx := strings.LastIndexByte(ip, ':'); idx != -1 {
			ip = ip[:idx]
		}
		if !isInternalIP(ip) {
			s.Log.Printf("internal-only rejected: %s", r.RemoteAddr)
			writeErr(w, http.StatusForbidden, "internal endpoint")
			return
		}
		next(w, r)
	}
}

// isInternalIP returns true if the IP is localhost or a private RFC1918 address.
func isInternalIP(ip string) bool {
	if ip == "127.0.0.1" || ip == "::1" || ip == "localhost" {
		return true
	}
	parsed := net.ParseIP(ip)
	if parsed == nil {
		return false
	}
	// 10.0.0.0/8
	if parsed.IsPrivate() {
		return true
	}
	return false
}

// handleFirebaseKeyProxy proxies the request to xmobile-dns /v1/domains/firebase-key.
// GET /internal/firebase-key?domain=X
// Protection: internal-only endpoint, accessible only from localhost or private network (RFC1918).
// Reads DNSURL and DNSAccessHash from config (same source as account-quota).
// Returns 503 if xmobile-dns is unreachable.
func (s *Server) handleFirebaseKeyProxy(w http.ResponseWriter, r *http.Request) {
	domain := strings.TrimSpace(r.URL.Query().Get("domain"))
	if domain == "" {
		writeErr(w, http.StatusBadRequest, "domain parameter required")
		return
	}

	dnsURL := s.Config.DNSURL
	if dnsURL == "" {
		writeErr(w, http.StatusServiceUnavailable, "DNS URL not configured")
		return
	}

	reqURL := strings.TrimRight(dnsURL, "/") + "/v1/domains/firebase-key"
	parsed, err := url.Parse(reqURL)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, "invalid DNS URL")
		return
	}
	q := parsed.Query()
	q.Set("domain", domain)
	parsed.RawQuery = q.Encode()

	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Get(parsed.String())
	if err != nil {
		s.Log.Printf("firebase-key proxy: DNS request failed: %v", err)
		writeErr(w, http.StatusServiceUnavailable, "DNS unavailable")
		return
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to read response")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

// remoteIP extracts the real client IP from the request.
// Checks X-Forwarded-For header first, then falls back to RemoteAddr.
func remoteIP(r *http.Request) string {
	// Check X-Forwarded-For header (for reverse proxy)
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		// Take the first IP in the chain
		for _, ip := range strings.Split(xff, ",") {
			ip = strings.TrimSpace(ip)
			if ip != "" {
				return ip
			}
		}
	}

	// Check X-Real-IP header
	if xri := r.Header.Get("X-Real-IP"); xri != "" {
		return strings.TrimSpace(xri)
	}

	// Fall back to RemoteAddr (format: "ip:port")
	host := r.RemoteAddr
	if idx := strings.LastIndexByte(host, ':'); idx != -1 {
		return host[:idx]
	}
	return host
}
