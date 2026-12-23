// Package dnsquota talks to xmobile-dns account-quota (XOR blob).
package dnsquota

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type Payload struct {
	Enabled     bool  `json:"e"`
	MaxAccounts int   `json:"m"`
	UnixSec     int64 `json:"t"`
}

// Result: Managed=false — домен НЕ в domain_records каталога («обычный» домен):
// лимитов пользователей нет; Payload валиден только при Managed=true.
type Result struct {
	Managed bool
	Payload Payload
}

type Client struct {
	BaseURL    string
	AccessHash string
	HTTP       *http.Client
}

func (c *Client) configured() bool {
	return strings.TrimSpace(c.BaseURL) != "" && strings.TrimSpace(c.AccessHash) != ""
}

// Fetch получает account-quota из каталога. Домен без строки в domain_records
// (или с чужим hash) каталог помечает managed=false — «обычный» домен,
// лимитов пользователей у него нет.
func (c *Client) Fetch(ctx context.Context, domain string) (Result, error) {
	if !c.configured() {
		return Result{}, fmt.Errorf("dns quota client not configured")
	}
	body, _ := json.Marshal(map[string]string{
		"domain":      domain,
		"access_hash": c.AccessHash,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.BaseURL, "/")+"/v1/domains/account-quota", bytes.NewReader(body))
	if err != nil {
		return Result{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return Result{}, err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return Result{}, fmt.Errorf("dns quota HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var wrap struct {
		Managed bool   `json:"managed"`
		P       string `json:"p"`
	}
	if err := json.Unmarshal(raw, &wrap); err != nil {
		return Result{}, fmt.Errorf("dns quota: bad response")
	}
	if !wrap.Managed {
		return Result{Managed: false}, nil
	}
	if wrap.P == "" {
		return Result{}, fmt.Errorf("dns quota: bad response (missing p)")
	}
	p, err := Decrypt(c.AccessHash, wrap.P)
	if err != nil {
		return Result{}, err
	}
	return Result{Managed: true, Payload: p}, nil
}

// PromoStatsRow matches the xmobile-dns payload.
type PromoStatsRow struct {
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

// SendPromoStats sends aggregated promo stats to xmobile-dns.
// No auth: xmobile-dns accepts promo-stats without access_hash (domain verify only).
func (c *Client) SendPromoStats(rows []PromoStatsRow) error {
	if strings.TrimSpace(c.BaseURL) == "" {
		return fmt.Errorf("dns promo client not configured")
	}
	body, _ := json.Marshal(map[string]any{
		"rows": rows,
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		strings.TrimRight(c.BaseURL, "/")+"/v1/admin/promo-stats",
		bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := c.HTTP
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("promo-stats HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	return nil
}

func Decrypt(accessHash, blobB64 string) (Payload, error) {
	cipher, err := base64.StdEncoding.DecodeString(blobB64)
	if err != nil {
		return Payload{}, err
	}
	key := sha256.Sum256([]byte(accessHash))
	raw := make([]byte, len(cipher))
	for i := range cipher {
		raw[i] = cipher[i] ^ key[i%len(key)]
	}
	var p Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return Payload{}, err
	}
	return p, nil
}
