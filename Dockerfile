# syntax=docker/dockerfile:1
FROM golang:1.25-alpine AS builder

RUN apk add --no-cache build-base

WORKDIR /src

COPY go.mod go.sum ./

RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download

COPY . .

RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=1 GOOS=linux go build \
    -p 10 \
    -trimpath \
    -ldflags="-s -w -extldflags '-static'" \
    -o /out/server .

FROM alpine:3.20
RUN apk add --no-cache ca-certificates git
COPY --from=builder /out/server /usr/local/bin/server

ENV HTTP_ADDR=:8080
EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/server"]
