package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync"
	"time"
)

type Stream struct {
	Name        string `json:"name"`
	URL         string `json:"url"`
	Description string `json:"description"`
	Available   bool   `json:"available"`
	LastChecked string `json:"last_checked"`
}

type Config struct {
	Streams              []Stream `json:"streams"`
	CheckIntervalSeconds int      `json:"check_interval_seconds"`
}

type StreamStatus struct {
	Streams     []Stream `json:"streams"`
	LastUpdated string   `json:"last_updated"`
}

var (
	config       Config
	streamStatus StreamStatus
	statusMutex  sync.RWMutex
)

func loadConfig(path string) error {
	file, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("failed to read config file: %w", err)
	}

	if err := json.Unmarshal(file, &config); err != nil {
		return fmt.Errorf("failed to parse config file: %w", err)
	}

	if config.CheckIntervalSeconds <= 0 {
		config.CheckIntervalSeconds = 30
	}

	return nil
}

func checkStreamAvailability(url string) bool {
	client := &http.Client{
		Timeout: 10 * time.Second,
	}

	resp, err := client.Head(url)
	if err != nil {
		// Try GET if HEAD fails
		resp, err = client.Get(url)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		// Read a small amount to verify it's a valid response
		buf := make([]byte, 1024)
		_, _ = io.ReadAtLeast(resp.Body, buf, 1)
	} else {
		defer resp.Body.Close()
	}

	return resp.StatusCode >= 200 && resp.StatusCode < 400
}

func updateStreamStatus() {
	statusMutex.Lock()
	defer statusMutex.Unlock()

	now := time.Now().Format(time.RFC3339)
	streams := make([]Stream, len(config.Streams))

	for i, s := range config.Streams {
		streams[i] = Stream{
			Name:        s.Name,
			URL:         s.URL,
			Description: s.Description,
			Available:   checkStreamAvailability(s.URL),
			LastChecked: now,
		}
		log.Printf("Stream '%s' (%s): available=%v", streams[i].Name, streams[i].URL, streams[i].Available)
	}

	streamStatus = StreamStatus{
		Streams:     streams,
		LastUpdated: now,
	}
}

func periodicCheck(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// Initial check
	updateStreamStatus()

	for range ticker.C {
		updateStreamStatus()
	}
}

func handleStatus(w http.ResponseWriter, r *http.Request) {
	statusMutex.RLock()
	defer statusMutex.RUnlock()

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	json.NewEncoder(w).Encode(streamStatus)
}

func handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	json.NewEncoder(w).Encode(map[string]string{"status": "healthy"})
}

func handleRefresh(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	go updateStreamStatus()

	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	json.NewEncoder(w).Encode(map[string]string{"status": "refresh initiated"})
}

func corsMiddleware(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}

		next(w, r)
	}
}

func main() {
	configPath := os.Getenv("LCSM_CONFIG_PATH")
	if configPath == "" {
		configPath = "/etc/lcsm/streams.json"
	}

	port := os.Getenv("LCSM_PORT")
	if port == "" {
		port = "8090"
	}

	log.Printf("Loading configuration from %s", configPath)
	if err := loadConfig(configPath); err != nil {
		log.Fatalf("Failed to load config: %v", err)
	}

	log.Printf("Loaded %d streams, check interval: %d seconds", len(config.Streams), config.CheckIntervalSeconds)

	// Start periodic stream checking
	go periodicCheck(time.Duration(config.CheckIntervalSeconds) * time.Second)

	// Setup HTTP handlers
	http.HandleFunc("/api/status", corsMiddleware(handleStatus))
	http.HandleFunc("/api/refresh", corsMiddleware(handleRefresh))
	http.HandleFunc("/health", handleHealth)

	log.Printf("Starting LCSM backend on port %s", port)
	if err := http.ListenAndServe(":"+port, nil); err != nil {
		log.Fatalf("Server failed: %v", err)
	}
}
