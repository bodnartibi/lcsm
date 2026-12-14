# LCSM - Low Cost Streaming Multiplexer
# Makefile for common development and deployment tasks

.PHONY: help build start stop restart test logs status clean dev

# Default target
help:
	@echo "LCSM - Low Cost Streaming Multiplexer"
	@echo "Available targets:"
	@echo "  build        - Build all Docker images"
	@echo "  start        - Start all services"
	@echo "  stop         - Stop all services"
	@echo "  restart      - Restart all services"
	@echo "  logs         - Show logs from all services"
	@echo "  logs-backend - Show logs from backend service"
	@echo "  logs-frontend- Show logs from frontend service"
	@echo "  status       - Show service status"
	@echo "  clean        - Clean up containers and images"
	@echo "  dev          - Start in development mode (rebuild)"
	@echo "  test         - Test stream availability"
	@echo "  help         - Show this help message"

# Build all Docker images
build:
	@echo "Building LCSM Docker images..."
	docker-compose build

# Start all services
start:
	@echo "Starting LCSM services..."
	docker-compose up -d
	@echo "Services started. Access points:"
	@echo "  UI:      http://localhost:8091"
	@echo "  API:     http://localhost:8090/api/status"
	@echo "  Health:  http://localhost:8090/health"

# Stop all services
stop:
	@echo "Stopping LCSM services..."
	docker-compose down

# Restart all services
restart: stop start

# Show logs from all services
logs:
	docker-compose logs -f

# Show logs from backend service only
logs-backend:
	docker-compose logs -f backend

# Show logs from frontend service only
logs-frontend:
	docker-compose logs -f frontend

# Show service status
status:
	@echo "LCSM Service Status:"
	@echo "==================="
	docker-compose ps
	@echo
	@echo "Health Checks:"
	@echo "-------------"
	@curl -s http://localhost:8090/health > /dev/null 2>&1 && echo "Backend:  healthy" || echo "Backend:  unhealthy"
	@curl -s http://localhost:8091/ > /dev/null 2>&1 && echo "Frontend: healthy" || echo "Frontend: unhealthy"

# Clean up containers and images
clean:
	@echo "Cleaning up LCSM containers and images..."
	docker-compose down -v --rmi all --remove-orphans
	docker system prune -f

# Development mode - rebuild and start
dev:
	@echo "Starting LCSM in development mode..."
	docker-compose up -d --build
	@echo "Services started in development mode."
	@echo "  UI:  http://localhost:8091"
	@echo "  API: http://localhost:8090/api/status"

# Test stream availability
test:
	@echo "Testing stream availability..."
	@curl -s http://localhost:8090/api/status | python3 -m json.tool 2>/dev/null || \
		curl -s http://localhost:8090/api/status

# Add a stream to config (interactive)
add-stream:
	@echo "To add a stream, edit config/streams.json and restart the services."
	@echo "Example stream entry:"
	@echo '  {"name": "My Stream", "url": "http://example.com/stream.m3u8", "description": "Description"}'

# Backup configuration
backup:
	@echo "Creating backup..."
	@mkdir -p backups
	@tar -czf backups/lcsm-backup-$$(date +%Y%m%d_%H%M%S).tar.gz \
		config/ docker-compose.yml Makefile README.md
	@echo "Backup created in backups/ directory"
