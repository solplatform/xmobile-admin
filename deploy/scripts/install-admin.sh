#!/usr/bin/env bash
# Install xmobile-admin binary + systemd unit + geo tools. Run on every exchange node with Flexisip.
# Usage: sudo bash install-admin.sh /path/to/xmobile-admin-linux-amd64 /path/to/admin.env /path/to/update-geo.sh /path/to/build-geo-list
set -euo pipefail

BIN_SRC="${1:?binary path}"
ENV_SRC="${2:?env path}"
GEO_UPDATE="${3:-}"
BUILD_GEO_LIST="${4:-}"
INSTALL_ROOT="${INSTALL_ROOT:-/opt/xmobile/admin}"
ENV_DST="${ENV_DST:-/etc/xmobile/xmobile-admin.env}"

install -d -m 755 "$INSTALL_ROOT"
install -m 755 "$BIN_SRC" "$INSTALL_ROOT/xmobile-admin"
install -d -m 755 "$INSTALL_ROOT/geo"
install -d -m 755 "$INSTALL_ROOT/deploy/scripts"
install -d -m 755 /etc/xmobile

# Install geo database update script
if [[ -n "${GEO_UPDATE:-}" && -f "$GEO_UPDATE" ]]; then
  install -m 755 "$GEO_UPDATE" "$INSTALL_ROOT/deploy/scripts/update-geo.sh"
fi

# Install build-geo-list tool
if [[ -n "${BUILD_GEO_LIST:-}" && -f "$BUILD_GEO_LIST" ]]; then
  install -m 755 "$BUILD_GEO_LIST" "$INSTALL_ROOT/deploy/scripts/build-geo-list"
fi

if [[ "$(readlink -f "$ENV_SRC")" != "$(readlink -f "$ENV_DST")" ]]; then
  install -m 600 "$ENV_SRC" "$ENV_DST"
else
  chmod 600 "$ENV_DST"
fi

id -u xmobile >/dev/null 2>&1 || useradd --system --home "$INSTALL_ROOT" --shell /usr/sbin/nologin xmobile
chown -R xmobile:xmobile "$INSTALL_ROOT"

cat >/etc/systemd/system/xmobile-admin.service <<'UNIT'
[Unit]
Description=XMobile Admin API
After=network-online.target mysql.service mariadb.service docker.service
Wants=network-online.target

[Service]
Type=simple
User=xmobile
Group=xmobile
WorkingDirectory=/opt/xmobile/admin
EnvironmentFile=/etc/xmobile/xmobile-admin.env
# Single source for catalog secret (same file as Flexisip register agent on this node).
EnvironmentFile=-/etc/xmobile-dns-register.env
ExecStart=/opt/xmobile/admin/xmobile-admin
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
UNIT

cat >/etc/systemd/system/xmobile-admin-geo.timer <<'TIMER'
[Unit]
Description=XMobile Admin Geo Database Update Timer
Requires=xmobile-admin-geo.service

[Timer]
OnBootSec=5min
OnUnitActiveSec=1d
AccuracySec=1h
Persistent=true

[Install]
WantedBy=timers.target
TIMER

cat >/etc/systemd/system/xmobile-admin-geo.service <<'SERVICE'
[Unit]
Description=XMobile Admin Geo Database Update
After=network-online.target

[Service]
Type=oneshot
User=xmobile
Group=xmobile
WorkingDirectory=/opt/xmobile/admin
ExecStart=/opt/xmobile/admin/deploy/scripts/update-geo-wrapper.sh /opt/xmobile/admin/geo
StandardOutput=append:/opt/xmobile/admin/geo/update.log
StandardError=append:/opt/xmobile/admin/geo/update.log
SERVICE

# Create wrapper script for geo update (includes build-geo-list)
cat > /opt/xmobile/admin/deploy/scripts/update-geo-wrapper.sh <<'WRAPPER'
#!/usr/bin/env bash
set -euo pipefail
GEO_DIR="${1:-/opt/xmobile/admin/geo}"
BUILD_GEO_LIST="$GEO_DIR/../deploy/scripts/build-geo-list"
bash "$GEO_DIR/../deploy/scripts/update-geo.sh" "$GEO_DIR" "$BUILD_GEO_LIST"
WRAPPER
chmod 755 /opt/xmobile/admin/deploy/scripts/update-geo-wrapper.sh

# Allow admin process to read register env if opened from disk (not only EnvironmentFile).
if [[ -f /etc/xmobile-dns-register.env ]]; then
  chmod 640 /etc/xmobile-dns-register.env || true
  chgrp xmobile /etc/xmobile-dns-register.env 2>/dev/null || true
fi

# TLS leaf+key must be readable by user xmobile (same files as Flexisip — follow symlinks to target).
TLS_CERT="$(grep -E '^TLS_CERT_FILE=' "$ENV_DST" 2>/dev/null | cut -d= -f2- | tr -d '"' || true)"
TLS_KEY="$(grep -E '^TLS_KEY_FILE=' "$ENV_DST" 2>/dev/null | cut -d= -f2- | tr -d '"' || true)"
for f in "$TLS_CERT" "$TLS_KEY"; do
  if [[ -n "$f" && -e "$f" ]]; then
    real="$(readlink -f "$f" 2>/dev/null || echo "$f")"
    chmod 640 "$real" || true
    chgrp xmobile "$real" 2>/dev/null || true
  fi
done

systemctl daemon-reload
systemctl enable xmobile-admin
systemctl restart xmobile-admin
# Enable geo database auto-update timer
systemctl enable --now xmobile-admin-geo.timer
systemctl --no-pager --full status xmobile-admin || true
# Local health: HTTPS with catalog leaf (SAN=domain) — skip name check for 127.0.0.1.
if [[ -n "${TLS_CERT:-}" ]]; then
  curl -kfsS "https://127.0.0.1:8092/health" || true
else
  curl -fsS "http://127.0.0.1:8092/health" || true
fi
echo
echo "OK: xmobile-admin"
