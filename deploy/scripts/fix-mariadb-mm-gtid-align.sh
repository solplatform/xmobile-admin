#!/usr/bin/env bash
# Fix lab MM after identical bootstrap: align GTID slave_pos to peer's current
# binlog pos (skip divergent history), ensure repl user, START SLAVE.
set -euo pipefail
# shellcheck disable=SC1090
source "${1:?env file}"

: "${MYSQL_ROOT_PASSWORD:?}"
: "${REPL_USER:=xmobile_repl}"
: "${REPL_PASSWORD:?}"
: "${LOCAL_HOST:?}"
: "${PEER_HOST:?}"
: "${MYSQL_PORT:=3307}"

mysql_local() {
  docker exec -i xmobile-mariadb mariadb -uroot -p"${MYSQL_ROOT_PASSWORD}" "$@"
}

mysql_peer() {
  docker exec -i xmobile-mariadb mariadb -h"${PEER_HOST}" -P"${MYSQL_PORT}" -uroot -p"${MYSQL_ROOT_PASSWORD}" "$@"
}

echo "== repl user on local =="
mysql_local <<SQL
CREATE USER IF NOT EXISTS '${REPL_USER}'@'%' IDENTIFIED BY '${REPL_PASSWORD}';
GRANT REPLICATION SLAVE ON *.* TO '${REPL_USER}'@'%';
FLUSH PRIVILEGES;
SQL

PEER_POS=$(mysql_peer -N -e "SELECT @@GLOBAL.gtid_binlog_pos" | tr -d '\r')
echo "peer ${PEER_HOST} gtid_binlog_pos=${PEER_POS}"

echo "== reset local slave; set slave_pos to peer current =="
mysql_local <<SQL
STOP SLAVE;
RESET SLAVE ALL;
SET GLOBAL gtid_slave_pos='${PEER_POS}';
CHANGE MASTER TO
  MASTER_HOST='${PEER_HOST}',
  MASTER_PORT=${MYSQL_PORT},
  MASTER_USER='${REPL_USER}',
  MASTER_PASSWORD='${REPL_PASSWORD}',
  MASTER_USE_GTID=slave_pos;
START SLAVE;
SQL

sleep 2
mysql_local -e "SHOW SLAVE STATUS\G" | grep -E 'Master_Host|Slave_IO_Running|Slave_SQL_Running|Last_Error|Seconds_Behind|Using_Gtid' || true
