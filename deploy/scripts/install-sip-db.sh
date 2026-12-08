#!/usr/bin/env bash
# Install / refresh MariaDB schema + users for xmobile-admin + Flexisip SOCI.
# Required on every Flexisip node (or shared DB reachable by all nodes of the exchange).
# Usage: sudo bash install-sip-db.sh [/path/to/env]
set -euo pipefail

ENV_FILE="${1:-/etc/xmobile/xmobile-sip-db.env}"
if [[ ! -f "$ENV_FILE" ]]; then
  echo "missing env: $ENV_FILE" >&2
  exit 1
fi
# shellcheck disable=SC1090
source "$ENV_FILE"

MYSQL=(mysql)
if [[ "${USE_SUDO_MYSQL:-0}" == "1" ]]; then
  # Socket auth as system root — do not force TCP host.
  MYSQL=(sudo mysql)
elif [[ -n "${MYSQL_ROOT_PASSWORD:-}" ]]; then
  MYSQL=(mysql -uroot "-p${MYSQL_ROOT_PASSWORD}")
  if [[ -n "${MYSQL_HOST:-}" ]]; then
    MYSQL+=( -h "$MYSQL_HOST" )
  fi
  if [[ -n "${MYSQL_PORT:-}" ]]; then
    MYSQL+=( -P "$MYSQL_PORT" )
  fi
else
  echo "set MYSQL_ROOT_PASSWORD or USE_SUDO_MYSQL=1" >&2
  exit 1
fi

: "${XMOBILE_SIP_DB:=xmobile_sip}"
: "${XMOBILE_SIP_USER:=xmobile_sip}"
: "${XMOBILE_SIP_PASSWORD:?}"
: "${FLEXISIP_DB_USER:=flexisip}"
: "${FLEXISIP_DB_PASSWORD:?}"
: "${SEED_FILE:=}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SCHEMA="${SCRIPT_DIR}/../schema.sql"
if [[ ! -f "$SCHEMA" ]]; then
  SCHEMA="${SCRIPT_DIR}/schema.sql"
fi

echo "Applying schema from $SCHEMA"
"${MYSQL[@]}" < "$SCHEMA"

echo "Ensuring app users"
"${MYSQL[@]}" <<SQL
CREATE USER IF NOT EXISTS '${XMOBILE_SIP_USER}'@'%' IDENTIFIED BY '${XMOBILE_SIP_PASSWORD}';
CREATE USER IF NOT EXISTS '${XMOBILE_SIP_USER}'@'localhost' IDENTIFIED BY '${XMOBILE_SIP_PASSWORD}';
CREATE USER IF NOT EXISTS '${FLEXISIP_DB_USER}'@'%' IDENTIFIED BY '${FLEXISIP_DB_PASSWORD}';
CREATE USER IF NOT EXISTS '${FLEXISIP_DB_USER}'@'localhost' IDENTIFIED BY '${FLEXISIP_DB_PASSWORD}';
GRANT SELECT, INSERT, UPDATE, DELETE ON ${XMOBILE_SIP_DB}.* TO '${XMOBILE_SIP_USER}'@'%';
GRANT SELECT, INSERT, UPDATE, DELETE ON ${XMOBILE_SIP_DB}.* TO '${XMOBILE_SIP_USER}'@'localhost';
GRANT SELECT ON ${XMOBILE_SIP_DB}.accounts TO '${FLEXISIP_DB_USER}'@'%';
GRANT SELECT ON ${XMOBILE_SIP_DB}.accounts TO '${FLEXISIP_DB_USER}'@'localhost';
FLUSH PRIVILEGES;
SQL

if [[ -n "$SEED_FILE" && -f "$SEED_FILE" ]]; then
  echo "Seeding from $SEED_FILE"
  "${MYSQL[@]}" "$XMOBILE_SIP_DB" < "$SEED_FILE"
fi

echo "OK: ${XMOBILE_SIP_DB} ready"
