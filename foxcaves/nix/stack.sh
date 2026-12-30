# shellcheck shell=bash
# Runs foxCaves together with MariaDB and Redis, all as the current user.
# FOXCAVES_BIN and FCV_DEFAULT_CONFIG_ROOT are set by the flake wrapper.

ENVIRONMENT="${ENVIRONMENT:-testing}"
STATE_DIR="$(realpath -m "${FCV_STACK_STATE_DIR:-./data/stack}")"
# Kept short: unix socket paths are limited to ~108 bytes
FCV_RUN_DIR="$(mktemp -d /tmp/foxcaves-stack.XXXXXX)"
export ENVIRONMENT FCV_RUN_DIR
export FCV_STORAGE_ROOT="${STATE_DIR}/foxcaves"
export FCV_CONFIG_ROOT="${FCV_CONFIG_ROOT:-${FCV_DEFAULT_CONFIG_ROOT}}"

mkdir -p "${STATE_DIR}/mysql" "${STATE_DIR}/redis" "${FCV_STORAGE_ROOT}"

pids=()
# shellcheck disable=SC2329 # invoked via trap
cleanup() {
    trap - EXIT INT TERM
    if [ "${#pids[@]}" -gt 0 ]; then
        kill "${pids[@]}" 2>/dev/null || true
        wait "${pids[@]}" 2>/dev/null || true
    fi
    rm -rf "${FCV_RUN_DIR}"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

mysql_init=0
if [ ! -d "${STATE_DIR}/mysql/mysql" ]; then
    mysql_init=1
    mariadb-install-db --no-defaults --auth-root-authentication-method=normal \
        --user="$(id -un)" --datadir="${STATE_DIR}/mysql" >/dev/null
fi

mariadbd --no-defaults --user="$(id -un)" --datadir="${STATE_DIR}/mysql" \
    --socket="${FCV_RUN_DIR}/mysqld.sock" --pid-file="${FCV_RUN_DIR}/mysqld.pid" \
    --skip-networking &
pids+=("$!")

redis-server --port 0 --unixsocket "${FCV_RUN_DIR}/redis.sock" --unixsocketperm 700 \
    --dir "${STATE_DIR}/redis" --save '' --appendonly no &
pids+=("$!")

for _ in $(seq 1 60); do
    if mariadb-admin --no-defaults --socket="${FCV_RUN_DIR}/mysqld.sock" -u root ping >/dev/null 2>&1; then
        break
    fi
    sleep 0.5
done

if [ "${mysql_init}" -eq 1 ]; then
    mariadb --no-defaults --socket="${FCV_RUN_DIR}/mysqld.sock" -u root <<'SQL'
CREATE DATABASE IF NOT EXISTS foxcaves;
CREATE USER IF NOT EXISTS 'foxcaves'@'localhost' IDENTIFIED BY 'foxcaves';
GRANT ALL PRIVILEGES ON foxcaves.* TO 'foxcaves'@'localhost';
SQL
fi

"${FOXCAVES_BIN}" &
pids+=("$!")

# Exit (and tear everything down) as soon as any process dies
set +e
wait -n "${pids[@]}"
exit "$?"
