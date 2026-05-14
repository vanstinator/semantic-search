#!/bin/sh
set -eu

# Start Postgres in the background using its standard init/entrypoint, which
# handles first-run database creation via POSTGRES_USER/POSTGRES_PASSWORD/POSTGRES_DB.
docker-entrypoint.sh postgres &
PG_PID=$!

# Wait for Postgres to accept connections before starting the server.
until pg_isready -U "${POSTGRES_USER}" -d "${POSTGRES_DB}" -h 127.0.0.1 >/dev/null 2>&1; do
    sleep 1
done

# Forward signals to both processes for clean shutdown.
term() {
    kill -TERM "$SERVER_PID" 2>/dev/null || true
    kill -TERM "$PG_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
    wait "$PG_PID" 2>/dev/null || true
    exit 0
}
trap term INT TERM

DATABASE_URL="postgres://${POSTGRES_USER}:${POSTGRES_PASSWORD}@127.0.0.1:5432/${POSTGRES_DB}?sslmode=disable" \
    /usr/local/bin/server &
SERVER_PID=$!

# Exit when either process exits.
wait -n "$SERVER_PID" "$PG_PID"
term
