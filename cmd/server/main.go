package main

import (
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/xrpchange/xmobile-admin/internal/api"
	"github.com/xrpchange/xmobile-admin/internal/config"
	"github.com/xrpchange/xmobile-admin/internal/dnsquota"
	"github.com/xrpchange/xmobile-admin/internal/domaincap"
	"github.com/xrpchange/xmobile-admin/internal/geo"
	"github.com/xrpchange/xmobile-admin/internal/store"
)

func main() {
	time.Local = time.UTC

	cfg := config.Load()
	logger := log.New(os.Stdout, "xmobile-admin ", log.LstdFlags|log.LUTC)

	st, err := store.Open(cfg.MySQLDSN)
	if err != nil {
		logger.Fatalf("store: %v", err)
	}
	defer st.Close()

	capGuard := &domaincap.Guard{
		Store: st,
		Log:   logger,
		DNS: &dnsquota.Client{
			BaseURL:    cfg.DNSURL,
			AccessHash: cfg.DNSAccessHash,
		},
	}
	if cfg.DNSAccessHash == "" {
		logger.Printf("warning: DNS access hash empty (expected in /etc/xmobile-dns-register*.env) — using fallback domain account limit %d", domaincap.FallbackMaxAccounts)
	} else {
		logger.Printf("DNS quota client: url=%s hash=set", cfg.DNSURL)
	}

	// Initialize Geo manager (Sypex Geo City database)
	dbPath := os.Getenv("GEO_DB_PATH")
	if dbPath == "" {
		dbPath = "/opt/xmobile/admin/geo/SxGeoCity.dat"
	}
	geoMgr := geo.NewManager(logger, dbPath)
	defer geoMgr.Close()

	// Initialize promo stats accumulator (in-memory, flushes daily to xmobile-dns).
	promo := api.NewPromoStats(cfg.DNSURL, cfg.DNSAccessHash, logger)
	clicks := api.NewClickRecord(cfg.DNSURL, cfg.DNSAccessHash, logger)

	srvAPI := &api.Server{Store: st, Config: cfg, Log: logger, Cap: capGuard, Geo: geoMgr, Promo: promo, Clicks: clicks}
	httpSrv := &http.Server{
		Addr:         cfg.Listen,
		Handler:      srvAPI.Handler(),
		ReadTimeout:  cfg.ReadTimeout,
		WriteTimeout: cfg.WriteTimeout,
	}

	cert := strings.TrimSpace(cfg.TLSCertFile)
	key := strings.TrimSpace(cfg.TLSKeyFile)
	switch {
	case cert != "" && key != "":
		logger.Printf("listening HTTPS on %s cert=%s (UTC)", cfg.Listen, cert)
		if err := httpSrv.ListenAndServeTLS(cert, key); err != nil && err != http.ErrServerClosed {
			logger.Fatalf("https: %v", err)
		}
	case cert != "" || key != "":
		logger.Fatalf("TLS_CERT_FILE and TLS_KEY_FILE must both be set (got cert=%q key=%q)", cert, key)
	default:
		logger.Printf("warning: TLS_CERT_FILE/TLS_KEY_FILE unset — plain HTTP on %s (lab only)", cfg.Listen)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Fatalf("http: %v", err)
		}
	}
}
