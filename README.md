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
| `check_interval_seconds` | int | How often to check stream availability (default: 30) |
| `show_viewers` | bool | Count viewers and show the count on the page and in `/api/status` (default: true) |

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
      "last_checked": "2024-01-15T10:30:00Z"
    }
  ],
  "last_updated": "2024-01-15T10:30:00Z"
}
```

### POST /api/viewers
The page sends `{"session": "<32 hex digits>", "stream": "<id>"}` every 15 seconds while its video plays, and `{"session": "...", "leave": true}` when it is paused or closed. The answer has the current counts: `{"viewers": {"stream1": 12}}`.

- A viewer who stops reporting is dropped after 75 seconds.
- The session is a random ID that lives as long as the open page. There is no cookie, and no IP address is stored.
- Only viewers on the web page are counted, not players such as VLC. Two open tabs are two viewers.
- The count is informational: anyone can send made-up sessions.
- It is kept in memory and is back about 15 seconds after a restart.

### POST /api/refresh
Triggers immediate refresh of stream availability status.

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
