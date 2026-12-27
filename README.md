# Telegram File Bot (Go)

A Telegram file-delivery bot written in Go. It stores references to source-channel messages in MongoDB and delivers those messages to users through Telegram deep links. The repository is the Go implementation; the executable entry point is `cmd/bot`.

## Contents

- [Features](#features)
- [How file delivery works](#how-file-delivery-works)
- [Requirements](#requirements)
- [Configuration](#configuration)
- [Run locally](#run-locally)
- [Docker](#docker)
- [Deploy on Render](#deploy-on-render)
- [Deploy with systemd](#deploy-with-systemd)
- [Telegram commands](#telegram-commands)
- [Permissions and setup](#permissions-and-setup)
- [Database and background processing](#database-and-background-processing)
- [Health check and logging](#health-check-and-logging)
- [Tests and CI](#tests-and-ci)
- [Repository layout](#repository-layout)
- [Troubleshooting](#troubleshooting)

## Features

- **Deep-link file delivery:** generates Telegram `/start` links for saved source messages.
- **Single-file links:** create a link from a source message using `/file`.
- **Batch links:** collect multiple source messages and create one batch link using `/batch`.
- **Anime episode link workflow:** create individual episode links through `/anime`.
- **Force-subscription gate:** optionally require users to join configured channels before a file is delivered. The bot supports channel verification, join-request handling, and repair/check actions.
- **Auto-delete:** optionally schedule delivered messages for deletion after a configured interval.
- **After-delete response:** optionally send a configured follow-up message/button after the delivery messages are deleted.
- **Custom buttons and captions:** configure start/invalid messages, media, buttons, and related presentation settings through the settings interface.
- **Broadcasts:** queue a message for registered active users, with a confirmation step and a delivery report. Owners can use `/pin_broadcast` to request pinning of the broadcast copy.
- **Moderator administration:** manage moderators, ban/unban users, view statistics, and export database/file records.
- **URL shortener integration:** configure an HTTP(S) shortener endpoint and API token through `/set_shortener`.
- **Resilient background work:** supervised delivery and broadcast workers, interrupted-task recovery, and a MongoDB-backed polling lease.
- **Operational endpoint:** exposes an HTTP health endpoint for hosting platforms such as Render.

## How file delivery works

1. The bot is given source-channel message(s) through the file, batch, or anime workflow.
2. It stores the source chat/message references and generates a compact deep-link payload.
3. A user opens the resulting `https://t.me/<bot-username>?start=<payload>` link.
4. The bot validates the payload and, when force subscription is enabled, checks the required channel memberships.
5. The bot copies the saved source message(s) to the requesting user. Saved reply markup/buttons are retained where available.
6. If Auto Delete is enabled, the bot records a delivery task and schedules the delivered message(s) for deletion. The configured notice and optional after-delete response are applied by the delivery worker.

The bot copies source messages; it does not require the user to receive a publicly accessible direct file URL. The bot must be able to access the source chat and its messages.

## Requirements

- Go **1.27.5** (the module declares Go 1.27.5).
- A Telegram bot token from [@BotFather](https://t.me/BotFather).
- A MongoDB deployment and database. The broadcast worker uses MongoDB change streams, so the deployment must support change streams (for example, a replica set or sharded cluster; MongoDB Atlas clusters support this).
- Access to the Telegram source channel(s) used by the bot.
- Network access from the bot host to Telegram and MongoDB.

## Configuration

Create a local `.env` file from the example:

```sh
cp .env.example .env
```

Set the following variables:

| Variable | Required | Description |
|---|---:|---|
| `BOT_TOKEN` | Yes | Telegram bot token. |
| `MONGODB_URI` | Yes | MongoDB connection URI. |
| `MONGODB_DB_NAME` | Yes | Database name used by this bot. |
| `OWNER_ID` | Yes* | One or more positive Telegram user IDs, comma-separated. |
| `OWNER_IDS` | Yes* | Alternative comma-separated owner ID list. |
| `OWNER_ID_2`, `OWNER_ID_3`, … | No | Additional owner IDs; numbered entries are read in numeric order. |
| `SOURCE_CHANNEL_ID` | No | Default source channel ID for legacy/compact file records that do not contain their own source chat ID. |
| `DB_CHANNEL_ID` | No | Legacy alias used when `SOURCE_CHANNEL_ID` is not set. |
| `FORCE_JOIN_CHANNELS` | No | Comma-separated channel usernames/references used as the default force-join list. |
| `LOG_LEVEL` | No | Log verbosity: `DEBUG`, `INFO` (default), `WARN`, or `ERROR`. |
| `PORT` | No | HTTP listener port for health checks; defaults to `10000`. |

`OWNER_ID` and `OWNER_IDS` can both be supplied; their IDs are combined and de-duplicated. At least one owner ID is required. Environment variable names are read case-insensitively.

`SOURCE_CHANNEL_ID` takes precedence over the legacy `DB_CHANNEL_ID` alias. The source channel ID is not needed for records that already store their source chat ID.

`DEEPLINK_CHANNEL` appears in the example environment file for compatibility/reference, but it is not currently read by the Go configuration loader. Do not rely on it to configure a Go bot feature.

Never commit a real `.env` file or expose bot tokens, MongoDB credentials, or shortener API tokens.

## Run locally

Download dependencies and run the bot:

```sh
go mod download
go run ./cmd/bot
```

Build a binary:

```sh
go build -o bin/bot ./cmd/bot
./bin/bot
```

The process loads `.env` when present, then reads process environment variables. Startup requires valid bot and MongoDB configuration. The bot waits and retries if MongoDB is temporarily unavailable.

## Docker

Build the image from the repository root:

```sh
docker build -t telegram-file-bot .
```

Run it with environment variables supplied by your deployment environment:

```sh
docker run --rm \
  -e BOT_TOKEN='your-bot-token' \
  -e OWNER_ID='123456789' \
  -e MONGODB_URI='mongodb+srv://...' \
  -e MONGODB_DB_NAME='telegram_file_bot' \
  -e PORT='10000' \
  -p 10000:10000 \
  telegram-file-bot
```

The Dockerfile builds a static Linux binary in a Go 1.27.5 Alpine build stage and runs it in a minimal Alpine runtime as a non-root user. The container exposes port 10000.

## Deploy on Render

Create a **Web Service** connected to this repository and use the following settings:

| Setting | Value |
|---|---|
| Runtime | Go |
| Branch | `main` (or the branch you intend to deploy) |
| Build command | `go build -o bin/bot ./cmd/bot` |
| Start command | `./bin/bot` |
| Health check path | `/health` |

Add the required environment variables from the [Configuration](#configuration) section in the Render service settings. Render supplies `PORT`; the application listens on that port (and defaults to 10000 when it is absent).

The service starts its HTTP health server, connects to MongoDB, acquires the polling lease, restores rate limits, validates its Telegram identity, starts long polling, and then starts workers and command registration. Use `/health` for Render deploy checks and `/ready` to verify polling readiness.

## Deploy with systemd

An example unit is provided at `deploy/file-bot.service.example`. Copy it to `/etc/systemd/system/file-bot.service` and edit the user, working directory, and executable path to match the host. Ensure the service environment contains the required variables (or provide a readable `.env` in the working directory).

Example commands after adapting the unit:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now file-bot
sudo systemctl status file-bot
sudo journalctl -u file-bot -f
```

## Telegram commands

The public command menu exposes `/start`. Only configured owners receive administrative commands. Moderator records do not authorize commands, callbacks, inputs or Force Subscribe exemptions.

### User

| Command | Description |
|---|---|
| `/start` | Start the bot or open a file/batch deep link. |

### Owner commands

| Command | Description |
|---|---|
| `/settings`, `/commands` | Open the interactive settings and command panel. |
| `/file` | Start creating a file link from source messages. |
| `/anime` | Start the anime episode-link workflow. |
| `/batch` | Start collecting messages for a batch link. |
| `/shortener` | Shorten a URL using the configured provider. |
| `/stats` | View bot statistics. |
| `/broadcast` | Broadcast the message being replied to; requires confirmation. |
| `/ban <telegram-user-id>` | Ban a user. |
| `/unban <telegram-user-id>` | Unban a user. |
| `/cancel` | Cancel the current interactive operation. |
| `/set_start on\|off` | Enable or disable the start message. |
| `/set_start_text <text>` | Set the start message text. |
| `/set_invalid on\|off` | Enable or disable the invalid-post message. |
| `/set_invalid_text <text>` | Set the invalid-post text. |
| `/set_auto_delete on\|off` | Enable or disable Auto Delete. |
| `/set_auto_delete_time <minutes>` | Set the Auto Delete interval. |
| `/set_notice <text>` | Set the Auto Delete notice. |
| `/set_after_delete on\|off` | Enable or disable the after-delete response. |
| `/set_after_delete_text <text>` | Set the after-delete response text. |
| `/set_after_delete_button <text>` | Set the after-delete button text. |
| `/set_shortener <api-url> <api-token>` | Validate and configure the shortener provider. |

### Owner only

| Command | Description |
|---|---|
| `/pin_broadcast` | Broadcast the replied-to message and request pinning of each delivered copy. |
| `/add_mod <telegram-user-id>` | Add a moderator. |
| `/del_mod <telegram-user-id>` | Remove a moderator. |
| `/export` | Export database collections. |
| `/export_files` | Export file records. |

**Broadcast usage:** send or select the message to distribute, reply to it with `/broadcast` (or `/pin_broadcast` as an owner), review the recipient count, and confirm using the inline confirmation buttons. Only one pending/active broadcast draft per administrator is allowed.

**Auto Delete intervals:** `2`, `5`, `10`, `15`, `30`, `60`, `180`, `360`, `720`, or `1440` minutes. After Delete can only be enabled while Auto Delete is enabled. The settings panel also exposes additional presentation and force-join configuration.

## Permissions and setup

- Add the bot to each source channel and grant the access needed to read/copy source messages. For channel operations such as managing join requests or creating/reusing invite links, grant the relevant administrator permissions.
- Configure the default source channel using `SOURCE_CHANNEL_ID` only when needed for older/compact records without a stored source chat ID.
- Configure required force-join channels through `FORCE_JOIN_CHANNELS` or the settings interface. The bot needs enough channel access to verify membership and handle join requests.
- Add owner Telegram numeric IDs to the environment. Owners can manage moderator records. Exports require a private owner chat.
- Users are registered as active users when they interact with the bot through `/start`. Broadcast recipients are drawn from the bot's active-user records.

## Database and background processing

Startup does not purge a legacy database, drop existing indexes or rewrite user collections. Before upgrading an older installation, confirm that user buckets use comma-separated string `id` fields and bans use the canonical singleton. Incompatible user storage blocks startup for review. Back up first and obtain approval before migrating old formats or changing obsolete indexes.

Workers start only on the polling instance. The existing lease, Telegram long poll, MongoDB streams, driver maintenance and daily timer remain essential. Recovery reads a retry deadline at lease acquisition and updates it only on rate limits. Startup also recovers overdue deletion tasks. No extra recurring probes are needed. Treat partial or unknown deliveries, exhausted deletions and unconfirmed broadcast reports as requiring reconciliation. Check the actual messages before replay. Never retry an entire pinned broadcast for a pin failure.

Run optional Linux fixtures with a disposable replica set named `local` bound to `127.0.0.1:27099` and `go test -race -tags integration ./internal/handlers -run TestLocalDelivery -count=1`. Tests create and drop only randomly named fixture databases. Run the measurement harness separately without the race detector using `go test -tags integration ./internal/handlers -run TestLocalMeasure -count=1 -v`. Telegram responses are simulated.


The bot uses the MongoDB database selected by `MONGODB_DB_NAME`. It creates/maintains indexes and migrates user storage during startup. Main collections used by the implementation include:

- `users` and `banned_users` — user records and ban state.
- `files` — saved file/source-message records.
- `settings` and `moderators` — bot configuration and moderator records.
- `tasks` and `delivery_requests` — scheduled delivery/deletion work and request idempotency.
- `broadcast_drafts`, `broadcast_jobs`, and `broadcast_recipients` — queued broadcast state and per-recipient delivery status.
- `force_join_links` and pending join-request records — force-join link and request state.

Background workers handle scheduled delivery/deletion tasks, queued broadcasts, and daily database retention cleanup. Worker panics/exits are supervised and restarted. Daily cleanup is scheduled for 04:00 Asia/Kolkata and removes completed transient records, old broadcast drafts, and expired pending join requests.

Telegram polling uses a MongoDB lease so that only the process holding the active lease polls updates for the configured database. Run one intended production bot instance per bot/database deployment; additional instances share the lease rather than independently polling the same bot updates.

## Health check and logging

The HTTP server listens on `0.0.0.0:$PORT` (default `10000`) and responds on both `/` and `/health`.

- During startup all three paths return HTTP `503` with status `starting` by default.
- On Render, once MongoDB is ready and an existing lease blocks startup, `/` and `/health` return HTTP `200` with status `standby` for up to four minutes. This lets Render retire the previous instance. The replacement still needs the lease to start polling and workers. If the wait persists, check for another service using the same database.
- `/ready` stays at HTTP `503` throughout handoff. Do not use it as the Render deploy check.
- After initialization: HTTP `200` with status `ok`.

Logs are written to standard output using Go's structured `slog` logger. Set `LOG_LEVEL=DEBUG`, `INFO`, `WARN`, or `ERROR` to change verbosity.

## Tests and CI

Run all Go tests and static analysis locally:

```sh
go test ./... -count=1
go vet ./...
go build ./...
```

GitHub Actions workflows in `.github/workflows/` run build, vet, tests, and module tidy/checksum maintenance on the configured events. See the Actions tab for the latest run results.

## Repository layout

```text
.
├── cmd/
│   └── bot/                 # Application entry point and dispatcher
├── internal/
│   ├── config/              # Environment loading and validation
│   ├── database/            # MongoDB connection, repositories, migrations
│   ├── fsm/                 # In-memory conversation state
│   ├── handlers/            # Telegram commands, callbacks, and workflows
│   └── services/            # Delivery, Telegram helpers, permissions, workers
├── deploy/                  # Example systemd unit
├── .github/workflows/       # Build, test, and Go module workflows
├── Dockerfile
├── .env.example
├── go.mod
└── go.sum
```

## Troubleshooting

- **Configuration error at startup:** check that `BOT_TOKEN`, `MONGODB_URI`, `MONGODB_DB_NAME`, and at least one owner ID are set.
- **MongoDB connection keeps retrying:** verify the URI, network access/IP allow-list, credentials, database availability, and TLS settings. The broadcast worker also requires MongoDB change-stream support.
- **A file link is invalid or expired:** confirm that the record exists in the configured database and that the full deep-link payload was copied.
- **The bot cannot copy a source message:** verify that the bot can access the source chat/message and that the source message still exists.
- **Force-join verification or join requests fail:** verify the configured channel references and grant the bot the necessary channel permissions.
- **Broadcast does not start or finish:** check MongoDB change-stream availability, the broadcast worker logs, the active-user count, and the per-recipient delivery report.
- **Health check returns 503:** the process is still starting or has not completed initialization; inspect service logs for configuration or MongoDB errors.

---

For deployment-specific settings, keep the environment values in your hosting provider or secret manager rather than committing credentials to this repository.

The first `/anime` requests a links channel with posting permission. `/link_channel` updates it; existing pending collections retain their original destination. `/link_channel`, `/export` and `/export_files` are owner-only hidden commands. Previous command spellings are accepted as hidden aliases. `/set_after_delete_time` is an alias of `/set_auto_delete_time` because After Delete uses the Auto Delete timer.

Legacy databases are never reset at runtime. Historical versions accepted `LEGACY_MONGODB_DB_NAME` and revoked invites and cleared whole collections. Any future migration or backup plan requires separate operator review.
