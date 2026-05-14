#!/usr/bin/env bash
# Replicates an MCP agent calling code_search against a running server.
# Usage: ./scripts/code_search.sh [--project-root /path] [--top-k N] <query...>
#   --project-root, -p   Project to search. Defaults to $PWD.
#   --top-k, -k          Number of results (default 10).
# Environment:
#   MCP_ENDPOINT         Server URL (default http://localhost:3333/mcp).

set -euo pipefail

PROJECT_ROOT="$PWD"
TOP_K=10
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
        --top-k|-k)
            TOP_K="${2:?--top-k requires a value}"
            shift 2
            ;;
        --top-k=*)
            TOP_K="${1#*=}"
            shift
            ;;
        -h|--help)
            sed -n '2,8p' "$0"
            exit 0
            ;;
        --)
            shift
            break
            ;;
        -*)
            echo "unknown flag: $1" >&2
            exit 1
            ;;
        *)
            break
            ;;
    esac
done

if [[ $# -eq 0 ]]; then
    echo "usage: $0 [--project-root /path] [--top-k N] <query...>" >&2
    exit 1
fi

QUERY="$*"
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
            "clientInfo": {"name": "code_search.sh", "version": "0"}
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
    QUERY="$QUERY" PROJECT_ROOT="$PROJECT_ROOT" TOP_K="$TOP_K" \
    python3 -c '
import json, os
print(json.dumps({
    "jsonrpc": "2.0",
    "id": 1,
    "method": "tools/call",
    "params": {
        "name": "code_search",
        "arguments": {
            "project_root": os.environ["PROJECT_ROOT"],
            "query": os.environ["QUERY"],
            "top_k": int(os.environ["TOP_K"]),
        },
    },
}))
'
)"

OUTPUT_FILE="$(cd "$(dirname "$0")" && pwd)/output.json"
post -H "Mcp-Session-Id: $SESSION" -d "$PAYLOAD" \
    | python3 -c '
import json, sys
for line in sys.stdin:
    if line.startswith("data: "):
        print(json.dumps(json.loads(line[6:]), indent=2))
' \
    | tee "$OUTPUT_FILE"
echo "→ saved to $OUTPUT_FILE" >&2
