package api

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/xrpchange/xmobile-admin/internal/dnsquota"
)

// --- parseUint32 tests ---

func TestParseUint32(t *testing.T) {
	tests := []struct {
		in  string
		out uint32
	}{
		{"160", 160},
		{"0", 0},
		{"4294967295", 4294967295},
		{"", 0},
		{"abc", 0},
		{"123.456", 123},
	}
	for _, tc := range tests {
		got := parseUint32(tc.in)
		if got != tc.out {
			t.Errorf("parseUint32(%q) = %d, want %d", tc.in, got, tc.out)
		}
	}
}

// --- PromoStats.Record tests ---

func TestPromoStats_Record(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	p := &PromoStats{
		entries:         make(map[PromoStatsKey]*PromoStatsEntry),
		dnsClient:       &dnsquota.Client{},
		log:             logger,
		flushMinuteBase: 0,
		flushJitterMin:  0,
		flushTick:       5,
	}

	// Record a request.
	p.Record("RU", 499, "", 1234, "", "344900", "test.solsip.com")

	// Record another request with same key — count should increment.
	p.Record("RU", 499, "", 1234, "", "344900", "test.solsip.com")

	// Record a different key.
	p.Record("RU", 499, "", 5678, "", "", "test.solsip.com")

	p.mu.Lock()
	defer p.mu.Unlock()

	// Check first key has count 2.
	key1 := PromoStatsKey{
		StatDate:    time.Now().Format("2006-01-02"),
		Domain:      "test.solsip.com",
		CountryCode: "RU",
		RegionCode:  499,
		RegionName:  "",
		CityID:      1234,
		CityName:    "",
		PostalCode:  "344900",
	}
	entry1, ok := p.entries[key1]
	if !ok {
		t.Fatal("expected entry for key1")
	}
	if entry1.RequestCount != 2 {
		t.Errorf("entry1.RequestCount = %d, want 2", entry1.RequestCount)
	}

	// Check second key has count 1.
	key2 := PromoStatsKey{
		StatDate:    time.Now().Format("2006-01-02"),
		Domain:      "test.solsip.com",
		CountryCode: "RU",
		RegionCode:  499,
		RegionName:  "",
		CityID:      5678,
		CityName:    "",
		PostalCode:  "",
	}
	entry2, ok := p.entries[key2]
	if !ok {
		t.Fatal("expected entry for key2")
	}
	if entry2.RequestCount != 1 {
		t.Errorf("entry2.RequestCount = %d, want 1", entry2.RequestCount)
	}
}

// --- HTTP handler tests ---

func TestHandlePromoRequest(t *testing.T) {
	tests := []struct {
		name          string
		url           string
		expectedCode  int
		expectBody    string
		expectRecords int
	}{
		{
			name:          "full request",
			url:           "/v1/admin/promo/request?country_code=RU&region_code=499&city_id=1234&postal_code=344900&domain=test.solsip.com",
			expectedCode:  http.StatusOK,
			expectBody:    `{"ok":true}`,
			expectRecords: 1,
		},
		{
			name:          "missing domain",
			url:           "/v1/admin/promo/request?country_code=RU&region_code=499&city_id=1234&postal_code=344900",
			expectedCode:  http.StatusBadRequest,
			expectBody:    "domain parameter required",
			expectRecords: 0,
		},
		{
			name:          "empty params",
			url:           "/v1/admin/promo/request?domain=test.solsip.com",
			expectedCode:  http.StatusOK,
			expectBody:    `{"ok":true}`,
			expectRecords: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			logger := log.New(io.Discard, "", 0)
			promo := &PromoStats{
				entries:         make(map[PromoStatsKey]*PromoStatsEntry),
				dnsClient:       &dnsquota.Client{},
				log:             logger,
				flushMinuteBase: 0,
				flushJitterMin:  0,
			}

			srv := &Server{Promo: promo, Log: logger}

			req := httptest.NewRequest(http.MethodGet, tc.url, nil)
			rr := httptest.NewRecorder()

			srv.handlePromoRequest(rr, req)

			if rr.Code != tc.expectedCode {
				t.Errorf("status code = %d, want %d", rr.Code, tc.expectedCode)
			}
			body := strings.TrimSpace(rr.Body.String())
			if tc.expectBody != "" && !strings.Contains(body, tc.expectBody) {
				t.Errorf("body = %q, want %q", body, tc.expectBody)
			}

			promo.mu.Lock()
			count := len(promo.entries)
			promo.mu.Unlock()
			if count != tc.expectRecords {
				t.Errorf("record count = %d, want %d", count, tc.expectRecords)
			}
		})
	}
}

// --- dnsquota.SendPromoStats tests ---

func TestPromoStatsRow_JSON(t *testing.T) {
	row := dnsquota.PromoStatsRow{
		StatDate:     "2026-11-15",
		Domain:       "test.solsip.com",
		CountryCode:  "RU",
		RegionCode:   499,
		RegionName:   "Samara Oblast",
		CityID:       1234,
		CityName:     "Tolyatti",
		PostalCode:   "344900",
		RequestCount: 42,
	}

	data, err := json.Marshal(row)
	if err != nil {
		t.Fatalf("marshal failed: %v", err)
	}

	var decoded dnsquota.PromoStatsRow
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}

	if decoded.StatDate != row.StatDate {
		t.Errorf("StatDate = %q, want %q", decoded.StatDate, row.StatDate)
	}
	if decoded.Domain != row.Domain {
		t.Errorf("Domain = %q, want %q", decoded.Domain, row.Domain)
	}
	if decoded.CountryCode != row.CountryCode {
		t.Errorf("CountryCode = %q, want %q", decoded.CountryCode, row.CountryCode)
	}
	if decoded.RequestCount != row.RequestCount {
		t.Errorf("RequestCount = %d, want %d", decoded.RequestCount, row.RequestCount)
	}
}

func TestSendPromoStats_Unconfigured(t *testing.T) {
	client := &dnsquota.Client{}
	err := client.SendPromoStats([]dnsquota.PromoStatsRow{{}})
	if err == nil {
		t.Error("expected error for unconfigured client")
	}
	if !strings.Contains(err.Error(), "not configured") {
		t.Errorf("error = %q, want 'not configured'", err.Error())
	}
}

func TestClickRecord_FlushFailureKeepsEntriesAndRetries(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	var calls int
	fail := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	cr := &ClickRecord{
		entries:   make(map[PromoClickKey]*PromoClickEntry),
		dnsClient: &dnsquota.Client{BaseURL: srv.URL},
		log:       logger,
	}
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	cr.mu.Lock()
	cr.entries[PromoClickKey{StatDate: yesterday, Domain: "test.solsip.com", CountryCode: "RU"}] = &PromoClickEntry{ClickCount: 2}
	cr.mu.Unlock()

	// First tick: DNS returns 500 -> entries must be kept for retry.
	cr.maybeFlushClicks()
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	cr.mu.Lock()
	left := len(cr.entries)
	cr.mu.Unlock()
	if left != 1 {
		t.Fatalf("entries after failed flush = %d, want 1", left)
	}

	// Second tick: DNS OK -> flushed and cleared.
	fail = false
	cr.maybeFlushClicks()
	if calls != 2 {
		t.Fatalf("calls = %d, want 2", calls)
	}
	cr.mu.Lock()
	left = len(cr.entries)
	cr.mu.Unlock()
	if left != 0 {
		t.Fatalf("entries after successful flush = %d, want 0", left)
	}
}

func TestPromoStats_Dump(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	promo := &PromoStats{
		entries:         make(map[PromoStatsKey]*PromoStatsEntry),
		dnsClient:       &dnsquota.Client{},
		log:             logger,
		flushMinuteBase: 0,
		flushJitterMin:  0,
	}

	// Record some data.
	promo.Record("RU", 499, "", 1234, "", "344900", "test.solsip.com")
	promo.Record("RU", 499, "", 1234, "", "344900", "test.solsip.com")
	promo.Record("RU", 500, "", 5678, "", "", "other.solsip.com")

	// Dump should return all entries.
	rows := promo.Dump()
	if len(rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(rows))
	}

	// Check that counts are correct.
	foundTest := false
	foundOther := false
	for _, r := range rows {
		if r.Domain == "test.solsip.com" && r.PostalCode == "344900" {
			foundTest = true
			if r.RequestCount != 2 {
				t.Errorf("test request_count = %d, want 2", r.RequestCount)
			}
		}
		if r.Domain == "other.solsip.com" {
			foundOther = true
			if r.RequestCount != 1 {
				t.Errorf("other request_count = %d, want 1", r.RequestCount)
			}
		}
	}
	if !foundTest {
		t.Error("expected row for test.solsip.com")
	}
	if !foundOther {
		t.Error("expected row for other.solsip.com")
	}
}

func TestHandlePromoDump(t *testing.T) {
	logger := log.New(io.Discard, "", 0)
	promo := &PromoStats{
		entries:         make(map[PromoStatsKey]*PromoStatsEntry),
		dnsClient:       &dnsquota.Client{},
		log:             logger,
		flushMinuteBase: 0,
		flushJitterMin:  0,
	}

	// Record some data.
	promo.Record("RU", 499, "", 1234, "", "344900", "test.solsip.com")
	promo.Record("RU", 500, "", 5678, "", "", "other.solsip.com")

	srv := &Server{Promo: promo, Log: logger}

	req := httptest.NewRequest(http.MethodGet, "/v1/admin/promo/dump", nil)
	rr := httptest.NewRecorder()

	srv.handlePromoDump(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("status code = %d, want %d", rr.Code, http.StatusOK)
	}

	var resp map[string]any
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	total, ok := resp["total"].(float64)
	if !ok || int(total) != 2 {
		t.Errorf("total = %v, want 2", resp["total"])
	}

	rows, ok := resp["rows"].([]any)
	if !ok || len(rows) != 2 {
		t.Errorf("rows count = %d, want 2", len(rows))
	}
}
