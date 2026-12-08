#!/usr/bin/env bash
# Wire MariaDB async multi-master between two lab hosts (both accept writes).
# Run ONCE after both nodes have the same schema/data and mm my.cnf applied.
#
# Env file (example keys):
#   MYSQL_ROOT_PASSWORD=
#   REPL_USER=xmobile_repl
#   REPL_PASSWORD=
#   LOCAL_HOST=192.168.1.187
#   PEER_HOST=192.168.1.188
#   MYSQL_PORT=3307
#
# Usage: sudo bash setup-mariadb-mm-replication.sh /etc/xmobile/xmobile-mm-repl.env
set -euo pipefail

ENV_FILE="${1:-/etc/xmobile/xmobile-mm-repl.env}"
# shellcheck disable=SC1090
source "$ENV_FILE"

: "${MYSQL_ROOT_PASSWORD:?}"
: "${REPL_USER:=xmobile_repl}"
: "${REPL_PASSWORD:?}"
: "${LOCAL_HOST:?}"
: "${PEER_HOST:?}"
: "${MYSQL_PORT:=3307}"

mysql_local() {
  docker exec -i xmobile-mariadb mariadb -uroot -p"${MYSQL_ROOT_PASSWORD}" "$@"
}

echo "== ensure replication user on local ${LOCAL_HOST} =="
mysql_local <<SQL
CREATE USER IF NOT EXISTS '${REPL_USER}'@'%' IDENTIFIED BY '${REPL_PASSWORD}';
GRANT REPLICATION SLAVE ON *.* TO '${REPL_USER}'@'%';
FLUSH PRIVILEGES;
SQL

echo "== stop local slave (if any) =="
mysql_local -e "STOP SLAVE; RESET SLAVE ALL;" 2>/dev/null || true

echo "== point local -> peer ${PEER_HOST} =="
mysql_local <<SQL
CHANGE MASTER TO
  MASTER_HOST='${PEER_HOST}',
  MASTER_PORT=${MYSQL_PORT},
  MASTER_USER='${REPL_USER}',
  MASTER_PASSWORD='${REPL_PASSWORD}',
  MASTER_USE_GTID=slave_pos;
START SLAVE;
SQL

echo "== local slave status =="
mysql_local -e "SHOW SLAVE STATUS\G" | grep -E 'Slave_IO_Running|Slave_SQL_Running|Master_Host|Last_Error|Seconds_Behind' || true
echo "OK on ${LOCAL_HOST} (also run this script on the peer with LOCAL/PEER swapped)"
