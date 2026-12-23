package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xrpchange/xmobile-admin/internal/dnsquota"
	"github.com/xrpchange/xmobile-admin/internal/store"
)

// PromoStatsKey is the in-memory accumulator key.
type PromoStatsKey struct {
	StatDate    string // "YYYY-MM-DD"
	Domain      string
	CountryCode string // ISO 3166-1 alpha-2, e.g. "RU"
	RegionCode  uint32
	RegionName  string
	CityID      uint32
	CityName    string
	PostalCode  string
}

// PromoStatsEntry is a single accumulated row.
type PromoStatsEntry struct {
	Key          PromoStatsKey
	RequestCount uint64
}

// PromoStats is an in-memory accumulator that collects promo requests
// from all SIP nodes and sends aggregated daily stats to xmobile-dns.
//
// Flush schedule: 00:00 local server time ± 30 minutes random jitter.
// Each server instance generates its own jitter at startup to prevent
// thundering herd on xmobile-dns.
type PromoStats struct {
	mu            sync.Mutex
	entries       map[PromoStatsKey]*PromoStatsEntry
	lastFlushDate string // last date we successfully flushed
	dnsClient     *dnsquota.Client
	log           *log.Logger

	// Flush schedule (computed at startup from local time).
	flushHour       int
	flushMinuteBase int
	flushJitterMin  int // random 0..30
	flushTick       int // check interval in minutes (default 5)

	// forceResetLastFlush forces lastFlushDate to empty on next call to maybeFlush.
	// Set via env var XMOBILE_ADMIN_FORCE_FLUSH_PROMO=1 at startup.
	forceResetLastFlush bool
}

// NewPromoStats creates a new in-memory accumulator with a random flush schedule.
// Flush happens at 00:00 local time ± jitter (0..30 min).
// When XMOBILE_ADMIN_FORCE_FLUSH_PROMO=1 is set, lastFlushDate is cleared
// so that the previous day's data is flushed immediately.
func NewPromoStats(dnsURL string, logger *log.Logger) *PromoStats {
	// Random jitter 0..30 minutes.
	jitter := rand.Intn(31) // inclusive 0..30

	forceFlush := strings.TrimSpace(os.Getenv("XMOBILE_ADMIN_FORCE_FLUSH_PROMO")) == "1"

	p := &PromoStats{
		entries: make(map[PromoStatsKey]*PromoStatsEntry),
		dnsClient: &dnsquota.Client{
			BaseURL: dnsURL,
		},
		log:                 logger,
		flushMinuteBase:     0, // 00:00
		flushJitterMin:      jitter,
		flushTick:           5,
		forceResetLastFlush: forceFlush,
	}

	logger.Printf("promo-stats: flush schedule 00:%02d ± %d min (local), tick=%dm",
		p.flushMinuteBase, p.flushJitterMin, p.flushTick)
	if forceFlush {
		logger.Printf("promo-stats: FORCE FLUSH enabled — will flush previous day on next tick")
	}

	// Start background flush ticker.
	go p.runTicker()

	return p
}

// Record adds a promo request to the in-memory accumulator.
func (p *PromoStats) Record(countryCode string, regionCode uint32, regionName string, cityID uint32, cityName string, postalCode, domain string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	date := time.Now().Format("2006-01-02")
	key := PromoStatsKey{
		StatDate:    date,
		Domain:      domain,
		CountryCode: countryCode,
		RegionCode:  regionCode,
		RegionName:  regionName,
		CityID:      cityID,
		CityName:    cityName,
		PostalCode:  postalCode,
	}

	entry, ok := p.entries[key]
	if !ok {
		entry = &PromoStatsEntry{Key: key}
		p.entries[key] = entry
	}
	entry.RequestCount++
}

// PromoClickKey is the in-memory accumulator key for clicks.
type PromoClickKey struct {
	StatDate    string
	Domain      string
	CountryCode string
	RegionCode  uint32
	RegionName  string
	CityID      uint32
	CityName    string
}

// PromoClickEntry is a single accumulated click row.
type PromoClickEntry struct {
	Key        PromoClickKey
	ClickCount uint64
}

// ClickRecord is the in-memory accumulator for promo clicks.
type ClickRecord struct {
	mu        sync.Mutex
	entries   map[PromoClickKey]*PromoClickEntry
	dnsClient *dnsquota.Client
	log       *log.Logger
}

// NewClickRecord creates a new click accumulator.
// No access hash: xmobile-dns promo-clicks is unauthenticated.
func NewClickRecord(dnsURL string, logger *log.Logger) *ClickRecord {
	cr := &ClickRecord{
		entries:   make(map[PromoClickKey]*PromoClickEntry),
		dnsClient: &dnsquota.Client{BaseURL: dnsURL},
		log:       logger,
	}
	// Start background flush ticker.
	go cr.runTicker()
	return cr
}

// runTicker checks every 5 minutes if there are past days' clicks to flush.
func (p *ClickRecord) runTicker() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		p.maybeFlushClicks()
	}
}

// maybeFlushClicks flushes accumulated clicks for every past date (< today).
// Entries are removed only after a successful send, so a failed flush is
// retried on the next tick (same behaviour as PromoStats).
func (p *ClickRecord) maybeFlushClicks() {
	today := time.Now().Format("2006-01-02")

	p.mu.Lock()
	dates := make(map[string]struct{})
	for key := range p.entries {
		if key.StatDate < today {
			dates[key.StatDate] = struct{}{}
		}
	}
	p.mu.Unlock()

	for date := range dates {
		p.flushClicks(date)
	}
}

// RecordClick adds a promo click to the in-memory accumulator.
func (p *ClickRecord) RecordClick(countryCode string, regionCode uint32, regionName string, cityID uint32, cityName string, domain string) {
	p.mu.Lock()
	defer p.mu.Unlock()

	date := time.Now().Format("2006-01-02")
	key := PromoClickKey{
		StatDate:    date,
		Domain:      domain,
		CountryCode: countryCode,
		RegionCode:  regionCode,
		RegionName:  regionName,
		CityID:      cityID,
		CityName:    cityName,
	}

	entry, ok := p.entries[key]
	if !ok {
		entry = &PromoClickEntry{Key: key}
		p.entries[key] = entry
	}
	entry.ClickCount++
}

// runTicker checks every flushTick minutes if it's time to flush.
func (p *PromoStats) runTicker() {
	ticker := time.NewTicker(time.Duration(p.flushTick) * time.Minute)
	defer ticker.Stop()

	for range ticker.C {
		p.maybeFlush()
	}
}

// maybeFlush checks if it's time to flush yesterday's stats.
func (p *PromoStats) maybeFlush() {
	p.mu.Lock()
	defer p.mu.Unlock()

	now := time.Now()
	flushTime := time.Date(now.Year(), now.Month(), now.Day(),
		p.flushMinuteBase, p.flushMinuteBase+p.flushJitterMin, 0, 0, now.Location())

	// We want to flush YESTERDAY's data. The flush window opens at 00:MM+JITTER.
	// If now >= flushTime, we can flush yesterday's data.
	if now.Before(flushTime) {
		return
	}

	yesterday := now.AddDate(0, 0, -1).Format("2006-01-02")

	// Skip if already sent.
	if p.lastFlushDate == yesterday {
		return
	}

	// Force reset: clear lastFlushDate so the previous day's data is flushed.
	if p.forceResetLastFlush {
		p.log.Printf("promo-stats: force flush — resetting lastFlushDate")
		p.lastFlushDate = ""
		p.forceResetLastFlush = false
	}

	p.flushLocked(yesterday)
}

// flushLocked sends accumulated stats for the given date to xmobile-dns.
// Caller must hold p.mu.
func (p *PromoStats) flushLocked(date string) {
	// Collect entries for the target date.
	var rows []dnsquota.PromoStatsRow
	for key, entry := range p.entries {
		if key.StatDate == date {
			rows = append(rows, dnsquota.PromoStatsRow{
				StatDate:     key.StatDate,
				Domain:       key.Domain,
				CountryCode:  key.CountryCode,
				RegionCode:   key.RegionCode,
				RegionName:   key.RegionName,
				CityID:       key.CityID,
				CityName:     key.CityName,
				PostalCode:   key.PostalCode,
				RequestCount: entry.RequestCount,
			})
		}
	}

	if len(rows) == 0 {
		p.log.Printf("promo-stats: no entries for %s", date)
		return
	}

	p.log.Printf("promo-stats: flushing %d rows for %s", len(rows), date)

	// Send to xmobile-dns.
	if err := p.dnsClient.SendPromoStats(rows); err != nil {
		p.log.Printf("promo-stats: flush failed for %s: %v", date, err)
		// Don't mark as sent — will retry next tick/day.
		return
	}

	p.lastFlushDate = date

	// Clear sent entries.
	for k := range p.entries {
		if k.StatDate == date {
			delete(p.entries, k)
		}
	}

	p.log.Printf("promo-stats: flushed %d rows for %s successfully", len(rows), date)
}

// flushClicks sends accumulated clicks for the given date to xmobile-dns.
// Returns true on success (entries for date are cleared); false on failure (kept for retry).
func (p *ClickRecord) flushClicks(date string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	type clickRow struct {
		StatDate    string
		Domain      string
		CountryCode string
		RegionCode  uint32
		RegionName  string
		CityID      uint32
		CityName    string
		ClickCount  uint64
	}

	var rows []clickRow
	for key, entry := range p.entries {
		if key.StatDate == date {
			rows = append(rows, clickRow{
				StatDate:    key.StatDate,
				Domain:      key.Domain,
				CountryCode: key.CountryCode,
				RegionCode:  key.RegionCode,
				RegionName:  key.RegionName,
				CityID:      key.CityID,
				CityName:    key.CityName,
				ClickCount:  entry.ClickCount,
			})
		}
	}

	if len(rows) == 0 {
		return true
	}

	// Send clicks to xmobile-dns
	type clickPayload struct {
		Rows []struct {
			StatDate    string `json:"stat_date"`
			Domain      string `json:"domain"`
			CountryCode string `json:"country_code"`
			RegionCode  uint32 `json:"region_code"`
			RegionName  string `json:"region_name"`
			CityID      uint32 `json:"city_id"`
			CityName    string `json:"city_name"`
			ClickCount  uint64 `json:"click_count"`
		} `json:"rows"`
	}

	payload := clickPayload{
		Rows: make([]struct {
			StatDate    string `json:"stat_date"`
			Domain      string `json:"domain"`
			CountryCode string `json:"country_code"`
			RegionCode  uint32 `json:"region_code"`
			RegionName  string `json:"region_name"`
			CityID      uint32 `json:"city_id"`
			CityName    string `json:"city_name"`
			ClickCount  uint64 `json:"click_count"`
		}, len(rows)),
	}
	for i, r := range rows {
		payload.Rows[i] = struct {
			StatDate    string `json:"stat_date"`
			Domain      string `json:"domain"`
			CountryCode string `json:"country_code"`
			RegionCode  uint32 `json:"region_code"`
			RegionName  string `json:"region_name"`
			CityID      uint32 `json:"city_id"`
			CityName    string `json:"city_name"`
			ClickCount  uint64 `json:"click_count"`
		}{r.StatDate, r.Domain, r.CountryCode, r.RegionCode, r.RegionName, r.CityID, r.CityName, r.ClickCount}
	}

	body, _ := json.Marshal(payload)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost,
		strings.TrimRight(p.dnsClient.BaseURL, "/")+"/v1/admin/promo-clicks",
		bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	// No auth: xmobile-dns promo-clicks is unauthenticated.

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		p.log.Printf("promo-clicks: flush failed for %s: %v", date, err)
		return false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if resp.StatusCode != http.StatusOK {
		p.log.Printf("promo-clicks: HTTP %d for %s: %s", resp.StatusCode, date, strings.TrimSpace(string(raw)))
		return false
	}

	for k := range p.entries {
		if k.StatDate == date {
			delete(p.entries, k)
		}
	}
	p.log.Printf("promo-clicks: flushed %d rows for %s successfully", len(rows), date)
	return true
}

// handlePromoRequest tracks a promo request from the Android app.
// GET /v1/admin/promo/request?country_code={ISO}&region_code={ID}&region_name={NAME}&city_id={ID}&city_name={NAME}&postal_code={ZIP}&domain={DOMAIN}
func (s *Server) handlePromoRequest(w http.ResponseWriter, r *http.Request) {
	countryCode := r.URL.Query().Get("country_code")
	regionCodeStr := r.URL.Query().Get("region_code")
	regionName := strings.TrimSpace(r.URL.Query().Get("region_name"))
	cityIDStr := r.URL.Query().Get("city_id")
	cityName := strings.TrimSpace(r.URL.Query().Get("city_name"))
	postalCode := r.URL.Query().Get("postal_code")
	domain := r.URL.Query().Get("domain")

	if domain == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "domain parameter required"})
		return
	}

	// Domain verification: skip for promo/request (anti-spoofing not needed here).
	// The HTTP connection itself is authenticated by the TCP dial to the correct IP.
	// Catalog domains (solsip.com) may not have public DNS resolving to the server IP.

	var regionCode, cityID uint32
	if regionCodeStr != "" {
		regionCode = parseUint32(regionCodeStr)
	}
	if cityIDStr != "" {
		cityID = parseUint32(cityIDStr)
	}

	// Accumulate in memory.
	if s.Promo != nil {
		s.Promo.Record(countryCode, regionCode, regionName, cityID, cityName, postalCode, domain)
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePromoClick tracks a click on a promo banner.
// GET /v1/admin/promo/click?country_code={ISO}&region_code={ID}&region_name={NAME}&city_id={ID}&city_name={NAME}&domain={DOMAIN}
func (s *Server) handlePromoClick(w http.ResponseWriter, r *http.Request) {
	countryCode := r.URL.Query().Get("country_code")
	regionCodeStr := r.URL.Query().Get("region_code")
	regionName := strings.TrimSpace(r.URL.Query().Get("region_name"))
	cityIDStr := r.URL.Query().Get("city_id")
	cityName := strings.TrimSpace(r.URL.Query().Get("city_name"))
	domain := r.URL.Query().Get("domain")

	if domain == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "domain parameter required"})
		return
	}

	var regionCode, cityID uint32
	if regionCodeStr != "" {
		regionCode = parseUint32(regionCodeStr)
	}
	if cityIDStr != "" {
		cityID = parseUint32(cityIDStr)
	}

	if s.Clicks != nil {
		s.Clicks.RecordClick(countryCode, regionCode, regionName, cityID, cityName, domain)
	}

	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handlePromoDump returns the current in-memory accumulator state.
// GET /v1/admin/promo/dump — no auth required.
func (s *Server) handlePromoDump(w http.ResponseWriter, r *http.Request) {
	if s.Promo == nil {
		writeJSON(w, http.StatusOK, map[string]any{"rows": []any{}, "total": 0})
		return
	}
	rows := s.Promo.Dump()
	writeJSON(w, http.StatusOK, map[string]any{
		"rows":  rows,
		"total": len(rows),
	})
}

// handlePromoClicksDump returns the current in-memory click accumulator state.
// GET /v1/admin/promo/clicks/dump — no auth required.
func (s *Server) handlePromoClicksDump(w http.ResponseWriter, r *http.Request) {
	if s.Clicks == nil {
		writeJSON(w, http.StatusOK, map[string]any{"rows": []any{}, "total": 0})
		return
	}
	rows := s.Clicks.Dump()
	writeJSON(w, http.StatusOK, map[string]any{
		"rows":  rows,
		"total": len(rows),
	})
}

// Dump returns a snapshot of the current in-memory accumulator.
// Used by GET /v1/admin/promo/dump for debugging/monitoring.
func (p *PromoStats) Dump() []PromoDumpRow {
	p.mu.Lock()
	defer p.mu.Unlock()

	rows := make([]PromoDumpRow, 0, len(p.entries))
	for key, entry := range p.entries {
		rows = append(rows, PromoDumpRow{
			StatDate:     key.StatDate,
			Domain:       key.Domain,
			CountryCode:  key.CountryCode,
			RegionCode:   key.RegionCode,
			RegionName:   key.RegionName,
			CityID:       key.CityID,
			CityName:     key.CityName,
			PostalCode:   key.PostalCode,
			RequestCount: entry.RequestCount,
		})
	}
	return rows
}

// PromoDumpRow is the output of Dump().
type PromoDumpRow struct {
	StatDate     string `json:"stat_date"`
	Domain       string `json:"domain"`
	CountryCode  string `json:"country_code"`
	RegionCode   uint32 `json:"region_code"`
	RegionName   string `json:"region_name"`
	CityID       uint32 `json:"city_id"`
	CityName     string `json:"city_name"`
	PostalCode   string `json:"postal_code"`
	RequestCount uint64 `json:"request_count"`
}

// PromoClickDumpRow is the output of ClickRecord.Dump().
type PromoClickDumpRow struct {
	StatDate    string `json:"stat_date"`
	Domain      string `json:"domain"`
	CountryCode string `json:"country_code"`
	RegionCode  uint32 `json:"region_code"`
	RegionName  string `json:"region_name"`
	CityID      uint32 `json:"city_id"`
	CityName    string `json:"city_name"`
	ClickCount  uint64 `json:"click_count"`
}

// Dump returns a snapshot of the current in-memory click accumulator.
// Used by GET /v1/admin/promo/clicks/dump for debugging/monitoring.
func (p *ClickRecord) Dump() []PromoClickDumpRow {
	p.mu.Lock()
	defer p.mu.Unlock()

	rows := make([]PromoClickDumpRow, 0, len(p.entries))
	for key, entry := range p.entries {
		rows = append(rows, PromoClickDumpRow{
			StatDate:    key.StatDate,
			Domain:      key.Domain,
			CountryCode: key.CountryCode,
			RegionCode:  key.RegionCode,
			RegionName:  key.RegionName,
			CityID:      key.CityID,
			CityName:    key.CityName,
			ClickCount:  entry.ClickCount,
		})
	}
	return rows
}

// parseUint32 safely parses a string to uint32.
func parseUint32(s string) uint32 {
	var n uint64
	_, _ = fmt.Sscanf(s, "%d", &n)
	return uint32(n)
}

// handlePromoStatsProxy proxies weekly promo stats from xmobile-dns.
// GET /v1/admin/promo-stats?country_code=RU&region_code=499068&city_id=482283&postal_code=344900&postal_code=445001
// Returns weekly aggregated stats filtered by the given parameters.
// Auth: requires admin login (same as other admin endpoints).
func (s *Server) handlePromoStatsProxy(w http.ResponseWriter, r *http.Request, _ store.Account, _ string) {
	countryCode := strings.TrimSpace(r.URL.Query().Get("country_code"))
	regionCodeStr := strings.TrimSpace(r.URL.Query().Get("region_code"))
	cityIDStr := strings.TrimSpace(r.URL.Query().Get("city_id"))
	// postal_code может быть несколько — берём все значения
	postalCodes := r.URL.Query()["postal_code"]

	var regionCode, cityID uint32
	if regionCodeStr != "" {
		regionCode = parseUint32(regionCodeStr)
	}
	if cityIDStr != "" {
		cityID = parseUint32(cityIDStr)
	}

	// Build query for xmobile-dns
	dnsURL := s.Config.DNSURL
	if dnsURL == "" {
		writeErr(w, http.StatusServiceUnavailable, "DNS URL not configured")
		return
	}

	reqURL := dnsURL + "/v1/admin/promo-stats"
	req, err := http.NewRequestWithContext(r.Context(), "GET", reqURL, nil)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to build request")
		return
	}

	// Forward the filter params to xmobile-dns
	q := req.URL.Query()
	if countryCode != "" {
		q.Set("country_code", countryCode)
	}
	if regionCode > 0 {
		q.Set("region_code", strconv.FormatUint(uint64(regionCode), 10))
	}
	if cityID > 0 {
		q.Set("city_id", strconv.FormatUint(uint64(cityID), 10))
	}
	// Forward all postal_code values
	for _, pc := range postalCodes {
		pc = strings.TrimSpace(pc)
		if pc != "" {
			q.Add("postal_code", pc)
		}
	}
	req.URL.RawQuery = q.Encode()

	// Execute the request
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		s.Log.Printf("promo-stats-proxy: DNS request failed: %v", err)
		writeErr(w, http.StatusBadGateway, "failed to fetch stats from DNS")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		var errMsg string
		body := make([]byte, 1024)
		n, _ := resp.Body.Read(body)
		if n > 0 {
			errMsg = string(body[:n])
		}
		s.Log.Printf("promo-stats-proxy: DNS returned %d: %s", resp.StatusCode, errMsg)
		writeErr(w, resp.StatusCode, "DNS error")
		return
	}

	// Read and return the response
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "failed to read response")
		return
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	w.Write(body)
}
