# XMobile Admin API

Go HTTP API for corporate SIP account administration with an admin tree hierarchy.  
Flexisip Digest auth reads the same MySQL database via SOCI; this service manages accounts but does **not** store REGISTER contacts (handled by Redis).

All timestamps are stored in **UTC**.

## Features

- Full CRUD for SIP accounts (subscribers + admins)
- Owner-based admin tree with hierarchical permissions
- Digest auth compatibility with Flexisip (MD5/SHA)
- Rate limiting and promo statistics
- HA1 hash computation for SIP digest authentication
- Domain-based account caps
- Geo-location support via SypexGeo

## Requirements

- **Go 1.25.4+**
- **MySQL 8.0+** or **MariaDB 10.5+**

## Quick Start

```bash
# Database setup
mysql < deploy/schema.sql

# Environment variables
export MYSQL_DSN='user:password@tcp(127.0.0.1:3306)/xmobile_sip?parseTime=true&loc=UTC'
export LISTEN=':8092'
export XMOBILE_DNS_ACCESS_HASH='CHANGE_ME'

# Build and run
go build -o xmobile-admin ./cmd/server
./xmobile-admin
```

Without TLS configuration, the server falls back to plain HTTP (lab only). For production, set `TLS_CERT_FILE` and `TLS_KEY_FILE`.

## Configuration

Environment variables (see `deploy/xmobile-admin.env.example`):

| Variable | Description |
|---|---|
| `MYSQL_DSN` | MySQL connection string |
| `LISTEN` | HTTP listen address (e.g., `:8092`) |
| `SESSION_TTL` | Admin session TTL (duration, e.g., `24h`) |
| `TLS_CERT_FILE` | Path to TLS certificate (optional) |
| `TLS_KEY_FILE` | Path to TLS private key (optional) |
| `XMOBILE_DNS_ACCESS_HASH` | Access hash for DNS catalog authentication |

## Database Schema

```sql
-- Create database and tables
mysql < deploy/schema.sql

-- Optional: apply migrations
mysql < deploy/migrations/2026-08-27_account_comment.sql
```

## Project Structure

```
cmd/server/          # Main HTTP server entry point
cmd/build-geo-list/  # CLI tool for geo hierarchy building
internal/api/        # HTTP handlers, rate limiter, promo stats
internal/config/     # Configuration loading
internal/dnsquota/   # DNS catalog quota client
internal/domaincap/  # Domain account cap enforcement
internal/geo/        # Geo database manager
internal/ha1/        # HA1 hash computation
internal/store/      # MySQL database layer
deploy/              # Schema, examples, deployment scripts
```

## Deployment

Example systemd unit files are provided in `deploy/`. See `deploy/xmobile-admin.service.example` and `deploy/xmobile-admin-geo.timer.example`.

## License

MIT License. See [LICENSE](LICENSE) for details.
