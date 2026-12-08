#!/usr/bin/env bash
# fetch-firebase-key.sh — получает firebase-service-account.json от xmobile-admin.
#
# Использование:
#   fetch-firebase-key.sh <domain>
#
# Среда (из /etc/xmobile-dns-register.env или env vars):
#   XMOBILE_ADMIN_URL  — URL xmobile-admin (например, https://sip.xdexboard.com:8092)
#   XMOBILE_DNS_ACCESS_HASH — access_hash для аутентификации
#
# Результат:
#   Записывает JSON в /dev/shm/firebase-service-account.json (tmpfs)
#   Возвращает 0 при успехе, путь к файлу в $FIREBASE_KEY_PATH.

set -euo pipefail

DOMAIN="${1:?Usage: $0 <domain>}"
TARGET="/dev/shm/firebase-service-account.json"

# Читаем env из register file (тот же, что Flexisip boot/watch использует).
ENV_FILE="/etc/xmobile-dns-register.env"
if [[ -f "$ENV_FILE" ]]; then
    while IFS='=' read -r key value; do
        # Пропускаем комментарии и пустые строки
        [[ -z "$key" || "$key" =~ ^[[:space:]]*# ]] && continue
        # Убираем кавычки
        value="${value%\"}"
        value="${value#\"}"
        value="${value%\'}"
        value="${value#\'}"
        key="$(echo "$key" | xargs)"
        value="$(echo "$value" | xargs)"
        case "$key" in
            XMOBILE_ADMIN_URL)      export XMOBILE_ADMIN_URL="$value" ;;
            XMOBILE_ADMIN_API)      export XMOBILE_ADMIN_URL="${XMOBILE_ADMIN_URL:-$value}" ;;
            XMOBILE_DNS_ACCESS_HASH) export XMOBILE_DNS_ACCESS_HASH="$value" ;;
        esac
    done < "$ENV_FILE"
fi

# Fallback: env vars
ADMIN_URL="${XMOBILE_ADMIN_URL:-http://127.0.0.1:8092}"
HASH="${XMOBILE_DNS_ACCESS_HASH:-}"

if [[ -z "$HASH" ]]; then
    echo "ERROR: XMOBILE_DNS_ACCESS_HASH not set" >&2
    exit 1
fi

if [[ -z "$ADMIN_URL" ]]; then
    echo "ERROR: XMOBILE_ADMIN_URL not set" >&2
    exit 1
fi

# Запрашиваем ключ у xmobile-admin
RESPONSE=$(curl -sf -m 5 \
    -H "X-Access-Hash: $HASH" \
    "${ADMIN_URL}/internal/firebase-key?domain=${DOMAIN}" 2>&1) || {
    echo "ERROR: Failed to fetch firebase-key for domain=$DOMAIN from $ADMIN_URL" >&2
    exit 1
}

# Записываем в tmpfs
echo "$RESPONSE" > "$TARGET"
chmod 600 "$TARGET"

echo "$TARGET"
