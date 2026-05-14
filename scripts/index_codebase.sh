#!/usr/bin/env bash
# Replicates an MCP agent calling index_codebase against a running server.
# Usage: ./scripts/index-codebase.sh [--project-root /path]
#   --project-root, -p   Project to index. Defaults to $PWD.
# Environment:
#   MCP_ENDPOINT         Server URL (default http://localhost:3333/mcp).

set -euo pipefail

PROJECT_ROOT="$PWD"
while [[ $# -gt 0 ]]; do
    case "$1" in
        --project-root|-p)
            PROJECT_ROOT="${2:?--project-root requires a value}"
            shift 2
            ;;
        --project-root=*)
            PROJECT_ROOT="${1#*=}"
            shift
            ;;
        -h|--help)
            sed -n '2,7p' "$0"
            exit 0
            ;;
        *)
            echo "unknown argument: $1" >&2
            exit 1
            ;;
    esac
done

PROJECT_ROOT="$(cd "$PROJECT_ROOT" && pwd)"
ENDPOINT="${MCP_ENDPOINT:-http://localhost:3333/mcp}"

post() {
    curl -s -X POST "$ENDPOINT" \
        -H "Content-Type: application/json" \
        -H "Accept: application/json, text/event-stream" \
        "$@"
}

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
            "clientInfo": {"name": "index-codebase.sh", "version": "0"}
        }
    }' \
    | awk 'BEGIN{IGNORECASE=1} /^Mcp-Session-Id:/ {gsub(/[\r\n]/,""); print $2}')"

if [[ -z "$SESSION" ]]; then
    echo "error: server did not return Mcp-Session-Id" >&2
    exit 1
fi

post -H "Mcp-Session-Id: $SESSION" \
    -d '{"jsonrpc":"2.0","method":"notifications/initialized","params":{}}' \
    > /dev/null

PAYLOAD="$(
    PROJECT_ROOT="$PROJECT_ROOT" \
    python3 -c '
import json, os
print(json.dumps({
    "jsonrpc": "2.0",
    "id": 1,
    "method": "tools/call",
    "params": {
        "name": "index_codebase",
        "arguments": {"project_root": os.environ["PROJECT_ROOT"]},
    },
}))
'
)"

post -H "Mcp-Session-Id: $SESSION" -d "$PAYLOAD"
echo
