#!/usr/bin/env bash
# Replicates an MCP agent calling index_codebase against a running server.
# Usage: ./scripts/index-codebase.sh [project_root]
#   project_root defaults to the current working directory.

set -euo pipefail

PROJECT_ROOT="${1:-$PWD}"
PROJECT_ROOT="$(cd "$PROJECT_ROOT" && pwd)"
ENDPOINT="${MCP_ENDPOINT:-http://localhost:3333/mcp}"

post() {
    curl -s -X POST "$ENDPOINT" \
        -H "Content-Type: application/json" \
        -H "Accept: application/json, text/event-stream" \
        "$@"
}

# 1. initialize — capture the session id from the response headers
SESSION="$(curl -s -D - -o /dev/null -X POST "$ENDPOINT" \
    -H "Content-Type: application/json" \
    -H "Accept: application/json, text/event-stream" \
    -d '{
        "jsonrpc": "2.0",
        "id": 0,
        "method": "initialize",
        "params": {
            "protocolVersion": "2025-06-18",
            "capabilities": {},
            "clientInfo": {"name": "index.sh", "version": "0"}
        }
    }' \
    | awk 'BEGIN{IGNORECASE=1} /^Mcp-Session-Id:/ {gsub(/[\r\n]/,""); print $2}')"

if [[ -z "$SESSION" ]]; then
    echo "error: server did not return Mcp-Session-Id" >&2
    exit 1
fi

# 2. complete the handshake
post -H "Mcp-Session-Id: $SESSION" \
    -d '{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}' \
    > /dev/null

# 3. invoke index_codebase
post -H "Mcp-Session-Id: $SESSION" \
    -d "$(cat <<EOF
{
    "jsonrpc": "2.0",
    "id": 1,
    "method": "tools/call",
    "params": {
        "name": "index_codebase",
        "arguments": {"project_root": "$PROJECT_ROOT"}
    }
}
EOF
)"
echo
