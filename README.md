# Low-Cost Streaming Multiplexer (LCSM)

A lightweight web-based HLS stream multiplexer that allows users to switch between multiple streaming sources in real-time.

## Features

- **Stream Configuration**: Define multiple HLS streams in a JSON config file
- **Availability Monitoring**: Automatic periodic checking of stream availability
- **Web UI**: Modern, responsive interface for stream selection and playback
- **Instant Switching**: Quick stream switching without page reload
- **Docker Deployment**: Complete containerized deployment with docker-compose
- **REST API**: Backend API for stream status and manual refresh

## Architecture

```
┌─────────────────────────────────────────────────────────┐
│                     LCSM System                         │
├─────────────────────────────────────────────────────────┤
│  ┌─────────────┐    ┌─────────────┐    ┌─────────────┐ │
│  │   Frontend  │◄──►│   Backend   │◄──►│   Config    │ │
│  │   (nginx)   │    │    (Go)     │    │   (JSON)    │ │
│  │   :8091     │    │   :8090     │    │             │ │
│  └──────┬──────┘    └──────┬──────┘    └─────────────┘ │
│         │                  │                            │
│         │                  ▼                            │
│         │           ┌─────────────┐                     │
│         │           │   Stream    │                     │
│         │           │   Sources   │                     │
│         │           │ (HLS URLs)  │                     │
│         │           └─────────────┘                     │
│         │                                               │
│         ▼                                               │
│  ┌─────────────┐                                        │
│  │   Browser   │                                        │
│  │  (hls.js)   │                                        │
│  └─────────────┘                                        │
└─────────────────────────────────────────────────────────┘
```

## Requirements

- Docker & Docker Compose
- (Optional) Go 1.21+ for native development

## Quick Start

1. **Clone and configure:**
   ```bash
   cd lcsm
   # Edit config/streams.json with your streams
   ```

2. **Start the services:**
   ```bash
   make start
   ```

3. **Access the UI:**
   - Web UI: http://localhost:8091
   - API Status: http://localhost:8090/api/status

## Configuration

### Stream Configuration (`config/streams.json`)

```json
{
  "streams": [
    {
      "name": "Stream Name",
      "url": "http://example.com/stream.m3u8",
      "description": "Optional description"
    }
  ],
  "check_interval_seconds": 30
}
```

### Configuration Options

| Field | Type | Description |
|-------|------|-------------|
| `streams` | array | List of stream definitions |
| `streams[].name` | string | Display name for the stream |
| `streams[].url` | string | HLS playlist URL (.m3u8) |
| `streams[].description` | string | Optional description |
| `streams[].check_urls` | array | Optional. Playlist URLs the backend checks instead of `url`, e.g. each CDN at its internal address. Not shown to browsers |
| `streams[].id` | string | Unique, `a-z 0-9 -`. Needed for the viewer count and with `play_urls` |
| `streams[].play_urls` | array | Instead of `url`, when there is no core that redirects viewers: the public playlist URL of each CDN, in the order of `check_urls`. The browser plays `/api/play/<id>` |
| `streams[].player` | object | Optional. How far behind live the page plays the stream, in segments: `live_sync_segments` (where playback starts and stays, 1-10; hls.js default 3), `max_latency_segments` (falling further behind jumps back; default never), `catch_up_rate` (up to this speed, 1-2, to catch up after a stall; default 1, never faster). Sent to the page with the stream |
| `check_interval_seconds` | int | How often to check stream availability (default: 30) |
| `chat` | bool | A chat for every stream that has an `id` (default: true) |
| `show_viewers` | bool | Count viewers and show the count on the page and in `/api/status` (default: true) |
| `show_topology` | bool | Show the tree of CDN nodes (`topology`) read-only on the page and in `/api/topology` (default: false) |
| `topology` | array | The CDN nodes, as lcsc writes them: `id`, `level`, `parents`, `streams`, `serve`, `state`, `managed`, and `chain_urls` (per stream, the node's `/<stream>/health/chain` at an internal address; checked, never shown) |

## API Endpoints

### GET /api/play/{id}
For streams with `play_urls`: redirects (307) to a CDN that was live at the last check, round-robin. 404 if none is.

### GET /api/status
Returns current stream status with availability information.

**Response:**
```json
{
  "streams": [
    {
      "id": "stream1",
      "name": "Stream Name",
      "url": "http://example.com/stream.m3u8",
      "description": "Description",
      "available": true,
      "viewers": 12,
      "last_checked": "2024-01-15T10:30:00Z",
      "player": {"live_sync_segments": 2, "max_latency_segments": 5, "catch_up_rate": 1.2}
    }
  ],
  "last_updated": "2024-01-15T10:30:00Z"
}
```

`player` is there only when the stream has delay settings.

When the stream's playlists carry wall clock times (lcss `hls-program-date-time`), the single view shows how far behind live it plays ("4.2 s behind live"). It uses the server's clock (the `Date` header of `/api/status`) when this device's clock is clearly off.

### POST /api/viewers
The page sends `{"session": "<32 hex digits>", "stream": "<id>"}` every 15 seconds while its video plays, and `{"session": "...", "leave": true}` when it is paused or closed. The answer has the current counts: `{"viewers": {"stream1": 12}}`.

- A viewer who stops reporting is dropped after 75 seconds.
- The session is a random ID that lives as long as the open page. There is no cookie, and no IP address is stored.
- Only viewers on the web page are counted, not players such as VLC. Two open tabs are two viewers.
- The count is informational: anyone can send made-up sessions.
- It is kept in memory and is back about 15 seconds after a restart.

### Chat
One chat per stream that has an `id`. People pick a name when they write; there is no registration.

- `GET /api/chat/{id}/events`: server-sent events. `state` has `enabled` and the last 50 `messages`; it comes first, and again when a moderator changes something. `message` is one new message.
- `POST /api/chat/{id}` with `{"session": "<32 hex digits>", "name": "Anna", "text": "Hi"}`. Errors come as `{"error": "..."}`.

**Limits:** name 2-20 and message 1-300 characters, one message per 2 seconds per person, 10 per second per chat, and 2 requests per second per address (nginx).

**Names** are not protected: anyone can call themselves Anna. The `#tag` after the name is different for each browser.

**Moderation** only works inside the container, so there is no password and nothing to attack from the web:

```bash
docker exec lcsm-backend ./lcsm-backend chat list           # messages with their numbers
docker exec lcsm-backend ./lcsm-backend chat delete 12
docker exec lcsm-backend ./lcsm-backend chat mute 12        # silence the author, delete all they wrote
docker exec lcsm-backend ./lcsm-backend chat unmute         # allow all muted people again
docker exec lcsm-backend ./lcsm-backend chat off stream1    # or on
```

A muted person can come back with a new browser profile; stopping that would need logins. Messages, mutes and on/off are only in memory and are gone after a restart. Without HTTPS, messages travel unencrypted.

### GET /api/topology

Only with `show_topology`, otherwise 404. Per node: its place in the tree and, per stream, its `health`: `ok` while a health chain through it reaches the live stream, `down` when its own chain fails, `unknown` when it cannot be checked from here (a node that serves only the next level is seen through its children's chains). For checked nodes `path` lists the chain (`["e1", "s1", "core"]`). No addresses. The page shows it as a "CDN tree" panel, one row per level.

### POST /api/refresh
Triggers immediate refresh of stream availability status.

### GET /metrics

For Prometheus, on the backend's port only (the page's nginx passes only `/api/` on), and only from `LCSM_METRICS_ALLOW`: per stream (`stream` = its id, or its name) `lcsm_stream_available`, `lcsm_stream_sources`, `lcsm_stream_sources_up`, and with `show_viewers` `lcsm_viewers` (people watching on the page).

### GET /health
Health check endpoint.

## Usage

### Available Commands

```bash
make help           # Show all available commands
make build          # Build Docker images
make start          # Start services
make stop           # Stop services
make restart        # Restart services
make logs           # View all logs
make logs-backend   # View backend logs
make logs-frontend  # View frontend logs
make status         # Check service health
make clean          # Clean up everything
make dev            # Start in development mode (rebuild)
make test           # Test stream availability
```

### Adding Streams

1. Edit `config/streams.json`:
   ```json
   {
     "streams": [
       {
         "name": "Local LCSS Stream",
         "url": "http://192.168.1.100:8080/hls/master.m3u8",
         "description": "Stream from LCSS core"
       },
       {
         "name": "External Stream",
         "url": "http://example.com/live/stream.m3u8",
         "description": "External HLS stream"
       }
     ],
     "check_interval_seconds": 30
   }
   ```

2. Restart the services:
   ```bash
   make restart
   ```

## Integration with Other LC Projects

LCSM integrates seamlessly with other Low-Cost Computing streaming projects:

### With LCSS (Low Cost Streaming Stack)
```json
{
  "streams": [
    {
      "name": "LCSS Core",
      "url": "http://lcss-core:8080/hls/master.m3u8",
      "description": "Main stream from LCSS"
    },
    {
      "name": "LCSS CDN 1",
      "url": "http://lcss-cdn1:8081/playlist.m3u8",
      "description": "CDN edge stream"
    }
  ]
}
```

### With LCTC (SRT-HLS Transcoder)
```json
{
  "streams": [
    {
      "name": "Transcoded 1080p",
      "url": "http://lctc:8080/hls/1080p.m3u8",
      "description": "1080p transcoded stream"
    },
    {
      "name": "Transcoded 720p",
      "url": "http://lctc:8080/hls/720p.m3u8",
      "description": "720p transcoded stream"
    }
  ]
}
```

## Development

### Project Structure

```
lcsm/
├── backend/
│   ├── main.go           # Go backend application
│   ├── Dockerfile
│   └── go.mod
├── frontend/
│   ├── index.html        # Web UI with hls.js
│   ├── nginx.conf        # Nginx configuration
│   └── Dockerfile
├── config/
│   └── streams.json      # Stream configuration
├── docker-compose.yml
├── Makefile
├── .gitignore
└── README.md
```

### Native Development

**Backend:**
```bash
cd backend
go mod tidy
LCSM_CONFIG_PATH=../config/streams.json go run main.go
```

**Frontend:**
Simply open `frontend/index.html` in a browser, or serve with any HTTP server.

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `LCSM_CONFIG_PATH` | `/etc/lcsm/streams.json` | Path to config file |
| `LCSM_PORT` | `8090` | Backend HTTP port |
| `LCSM_METRICS_ALLOW` | loopback, private networks | Who may read `/metrics`: IP addresses or CIDR ranges, comma-separated |
| `LCSM_TRUSTED_PROXIES` (frontend) | - | Behind a proxy such as lcsc's HTTPS gateway: its addresses or CIDR ranges. The frontend then takes the viewer's address from `X-Forwarded-For`, so the chat's limit counts each viewer |

## Page tests

`frontend/tests/run_unit_tests.sh` runs the page's JavaScript in headless Chrome (no Node needed): `tests/unit.js` loads `index.html` in a frame and calls its functions, with a stand-in for hls.js. It checks the text helpers, the delay settings and the measured delay, the server clock correction, chat lines (what people write stays text), and the player's failover: two retries on the same CDN, then starting over from the core's URL, media error recovery, giving up once.

## Fuzz tests

`FuzzParseConfig` (streams.json) and `FuzzParseChain` (the X-LCS-Chain header of the nodes) run their seeds with every `go test`; to search: `go test -run=NONE -fuzz=FuzzParseConfig -fuzztime=1m` in `backend/`. Findings are kept in `testdata/fuzz/`.

## CI

`.github/workflows/ci.yml`: gofmt, `go vet`, `go test -race`, every fuzz target (`tools/fuzz.sh`, 20 s each; 5 min each in the nightly run), the page tests in Chrome, both images, shellcheck and gitleaks. Dependabot keeps the Go modules, the base images and the actions up to date.

## Troubleshooting

### Stream shows as unavailable
- Check if the stream URL is accessible from the backend container
- Verify the URL returns a valid HLS playlist
- Check backend logs: `make logs-backend`

### Video not playing
- Ensure the stream URL is CORS-enabled or served through the same origin
- Check browser console for HLS.js errors
- Verify the stream is actually an HLS playlist (.m3u8)

### Connection to backend failed
- Verify backend is running: `make status`
- Check if port 8090 is available
- Review backend logs for errors

## License

MIT License
