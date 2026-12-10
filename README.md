# Telegram File Bot (Go Migration)

100% feature-parity Golang migration of the Telegram File & Batch Delivery Bot (`gotgbot/v2` + `mongo-driver/v2` + `net/http`).

## Features Migrated

- **Exact MongoDB Schema Compatibility:** Connects directly to your existing MongoDB Atlas database without data loss (100k comma-separated user buckets, `BANNED_DOCUMENT_ID` cache, `files` 7-char Deepcodes / 22-char deeplinks, `settings`, `tasks`, `delivery_requests`, `force_join_links`, `pending_join_requests`, `broadcast_*`, `service_locks`).
- **All Commands & Inline Flows:** `/start`, `/file` (up to 50 files + compact URL button styles), `/batch` (up to 1,000 range items + 10-min timeout), `/anime` (dedicated chat `-1005822555597`, flood pacing, step-exact retry), `/settings`, `/broadcast`, `/pbroadcast`, `/shortener`, `/ban`, `/unban`, `/addmod`, `/delmod`, `/stats`, `/export`, `/exportfiles`, `/cancel`, plus all `/set*` command aliases.
- **Background Workers & Service Roles:** Supports `SERVICE_ROLE=all|polling|worker`, MongoDB Change Stream expiry & broadcast workers, 90s polling lease, daily `04:00 Asia/Kolkata` cleanup, and `/health` readiness endpoint (`503` -> `200`).

## Run Locally

```bash
cp .env.example .env
# Fill BOT_TOKEN, OWNER_ID, MONGODB_URI, MONGODB_DB_NAME, SOURCE_CHANNEL_ID
go mod tidy
go test ./...
go run ./cmd/bot
```

## Build Binary

```bash
go mod tidy
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bot ./cmd/bot
./bot
```

## Docker

```bash
docker build -t titania-go .
docker run --env-file .env -p 10000:10000 titania-go
```
