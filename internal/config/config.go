package config

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"time"
)

// Config from environment. All timestamps are UTC.
type Config struct {
	Listen           string
	TLSCertFile      string
	TLSKeyFile       string
	MySQLDSN         string
	SessionTTLHours  int
	ReadTimeout      time.Duration
	WriteTimeout     time.Duration
	CORSAllowOrigins []string
	// DNS catalog — авторитетный источник лимита пользователей (domain_records.max_accounts)
	// для каталоговых доменов. «Обычные» домены каталог помечает managed=false (без лимитов).
	// Prefer values from the node register env file (single source of truth).
	DNSURL        string
	DNSAccessHash string
	// Geo update — URLs для скачивания баз Sypex Geo и директория хранения.
	SxGeoCityURL string
	SxGeoInfoURL string
	GeoUpdateDir string
}

func Load() Config {
	ttl := envInt("SESSION_TTL_HOURS", 12)
	if ttl < 1 {
		ttl = 1
	}
	origins := strings.TrimSpace(os.Getenv("CORS_ALLOW_ORIGINS"))
	var list []string
	if origins != "" {
		for _, p := range strings.Split(origins, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				list = append(list, p)
			}
		}
	}

	// Single source on every node: /etc/xmobile-dns-register.env
	// (same file Flexisip register boot/watch/hourly uses).
	reg := loadRegisterEnv(registerEnvPath())
	dnsURL := firstNonEmpty(
		os.Getenv("XMOBILE_DNS_URL"),
		reg["XMOBILE_DNS_URL"],
		reg["XMOBILE_DNS_API"], // legacy alias on some nodes
		"https://dns.xdexboard.com",
	)
	dnsHash := firstNonEmpty(os.Getenv("XMOBILE_DNS_ACCESS_HASH"), reg["XMOBILE_DNS_ACCESS_HASH"], "")

	return Config{
		Listen:           env("LISTEN", ":8092"),
		TLSCertFile:      env("TLS_CERT_FILE", ""),
		TLSKeyFile:       env("TLS_KEY_FILE", ""),
		MySQLDSN:         env("MYSQL_DSN", "xmobile_sip:xmobile_sip@tcp(127.0.0.1:3306)/xmobile_sip?parseTime=true&loc=UTC"),
		SessionTTLHours:  ttl,
		ReadTimeout:      time.Duration(envInt("READ_TIMEOUT_SEC", 15)) * time.Second,
		WriteTimeout:     time.Duration(envInt("WRITE_TIMEOUT_SEC", 30)) * time.Second,
		CORSAllowOrigins: list,
		DNSURL:           dnsURL,
		DNSAccessHash:    dnsHash,
		SxGeoCityURL:     env("SXGEO_CITY_URL", "https://sypexgeo.net/assets/dumps/SxGeoCity_utf8.zip"),
		SxGeoInfoURL:     env("SXGEO_INFO_URL", "https://sypexgeo.net/assets/dumps/SxGeo_Info.zip"),
		GeoUpdateDir:     env("GEO_UPDATE_DIR", "/opt/xmobile/admin/geo"),
	}
}

func registerEnvPath() string {
	if p := strings.TrimSpace(os.Getenv("XMOBILE_DNS_REGISTER_ENV")); p != "" {
		return p
	}
	return "/etc/xmobile-dns-register.env"
}

func loadRegisterEnv(path string) map[string]string {
	out := map[string]string{}
	f, err := os.Open(path)
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.IndexByte(line, '=')
		if i <= 0 {
			continue
		}
		k := strings.TrimSpace(line[:i])
		v := strings.TrimSpace(line[i+1:])
		if len(v) >= 2 {
			if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
				v = v[1 : len(v)-1]
			}
		}
		out[k] = v
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func env(key, def string) string {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	return v
}

func envInt(key string, def int) int {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}
