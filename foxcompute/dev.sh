#!/usr/bin/env bash
# Runs the hub with an agent on this machine, without any login or cloud account.
set -euo pipefail
cd "$(dirname "$0")"
dir=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null; rm -rf "$dir"' EXIT
echo dev-agent-token > "$dir/token"
cat > "$dir/config.json" <<JSON
{"listen_admin": "127.0.0.1:8182", "listen_machine": "127.0.0.1:8181", "public_url": "http://127.0.0.1:8180",
 "state_file": "$dir/state.json", "agent_dir": "$dir", "agent_token_file": "$dir/token",
 "limits": {"servers": 3, "hourly_price": 3, "hours": 168, "request_price": 100}}
JSON
./bin/foxcompute-hub -config "$dir/config.json" &
sleep 1
# Machines without logins can't be claimed; nothing makes these, so claims stay without one
echo '{"claimable": true, "logins": 2, "login_port": 2300, "ssh": "localhost"}' > "$dir/meta.json"
./bin/foxcompute-agent -hub http://127.0.0.1:8181 -token-file "$dir/token" -meta "$dir/meta.json" &
# Stands in for the login, which sets the user's name
go run ./internal/devproxy
