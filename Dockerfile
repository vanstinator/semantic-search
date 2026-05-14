FROM golang:1.25-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/server .

FROM postgres:16-alpine

ENV POSTGRES_USER=app \
    POSTGRES_PASSWORD=app \
    POSTGRES_DB=app \
    PGDATA=/var/lib/postgresql/data \
    HTTP_ADDR=:8080

COPY --from=builder /out/server /usr/local/bin/server
COPY docker/entrypoint.sh /usr/local/bin/entrypoint.sh
RUN chmod +x /usr/local/bin/entrypoint.sh

VOLUME ["/var/lib/postgresql/data"]
EXPOSE 8080 5432

ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
