package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"
)

// Config holds the application configuration loaded from environment variables
type Config struct {
	JellyfinURL      string
	APIKey           string
	TotalUploadLimit int64 // in bps
	MinBitrateFloor  int64 // in bps
	MaxBitrateCap    int64 // in bps
	Port             string
	PollInterval     time.Duration
}

// JellyfinSession represents a simplified structure of the Jellyfin session API response
type JellyfinSession struct {
	Id             string `json:"Id"`
	UserName       string `json:"UserName"`
	Client         string `json:"Client"`
	DeviceName     string `json:"DeviceName"`
	PlayState      struct {
		IsPaused bool `json:"IsPaused"`
	} `json:"PlayState"`
	NowPlayingItem struct {
		Name string `json:"Name"`
		Type string `json:"Type"`
	} `json:"NowPlayingItem"`
}

var config Config

func main() {
	log.Println("Initializing Cerberus-QoS...")

	// Load configuration
	config = Config{
		JellyfinURL:      getEnv("JELLYFIN_URL", "http://jellyfin:8096"),
		APIKey:           os.Getenv("JELLYFIN_API_KEY"),
		TotalUploadLimit: getEnvInt64("TOTAL_UPLOAD_LIMIT", 15000000), // Default 15 Mbps
		MinBitrateFloor:  getEnvInt64("MIN_BITRATE_FLOOR", 2500000),   // Default 2.5 Mbps
		MaxBitrateCap:    getEnvInt64("MAX_BITRATE_CAP", 8000000),     // Default 8 Mbps
		Port:             getEnv("PORT", "8080"),
		PollInterval:     getEnvDuration("POLL_INTERVAL", "15s"),
	}

	if config.APIKey == "" {
		log.Fatal("ERROR: JELLYFIN_API_KEY environment variable is required")
	}

	log.Printf("Config loaded: URL=%s, UploadLimit=%d bps, Floor=%d bps, Cap=%d bps, PollInterval=%v",
		config.JellyfinURL, config.TotalUploadLimit, config.MinBitrateFloor, config.MaxBitrateCap, config.PollInterval)

	// Run initial synchronization
	if err := synchronizeQoS(); err != nil {
		log.Printf("Initial sync warning: %v", err)
	}

	// Start background polling ticker for resilience (self-healing)
	go startTicker()

	// Expose HTTP server for Webhooks
	http.HandleFunc("/webhook", handleWebhook)
	http.HandleFunc("/healthz", handleHealthz)

	log.Printf("Cerberus-QoS server starting on port %s...", config.Port)
	if err := http.ListenAndServe(":"+config.Port, nil); err != nil {
		log.Fatalf("Server failed to start: %v", err)
	}
}

// startTicker polls the Jellyfin session API periodically
func startTicker() {
	ticker := time.NewTicker(config.PollInterval)
	defer ticker.Stop()

	for range ticker.C {
		if err := synchronizeQoS(); err != nil {
			log.Printf("Background sync error: %v", err)
		}
	}
}

// handleWebhook handles incoming play/stop Webhooks from Jellyfin
func handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}
	defer r.Body.Close()

	log.Printf("Webhook received. Payload: %s", string(body))

	// Trigger immediate synchronization
	go func() {
		// Small delay to let Jellyfin update its session state internally before we query it
		time.Sleep(1 * time.Second)
		if err := synchronizeQoS(); err != nil {
			log.Printf("Webhook-triggered sync error: %v", err)
		}
	}()

	w.WriteHeader(http.StatusOK)
	w.Write([]byte("OK"))
}

func handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusOK)
	w.Write([]byte("Healthy"))
}

// synchronizeQoS queries Jellyfin, counts active sessions, computes the bitrate, and updates configuration
func synchronizeQoS() error {
	sessions, err := getActiveSessions()
	if err != nil {
		return fmt.Errorf("failed to get active sessions: %w", err)
	}

	// Filter and count active (playing, non-paused, actual media) sessions
	activeCount := int64(0)
	for _, s := range sessions {
		// We only count it if there is a media item playing and it is not paused
		if s.NowPlayingItem.Name != "" && !s.PlayState.IsPaused {
			activeCount++
			log.Printf("Active Stream: User=%s, Device=%s, Media=%s (%s)",
				s.UserName, s.DeviceName, s.NowPlayingItem.Name, s.NowPlayingItem.Type)
		}
	}

	log.Printf("Total active streams playing: %d", activeCount)

	// Calculate target bitrate limit
	var targetLimit int64
	if activeCount == 0 {
		// If no one is streaming, reset the limit to maximum capacity to be ready for the next stream
		targetLimit = config.MaxBitrateCap
	} else {
		// Distribute bandwidth equally among active streams
		calculated := config.TotalUploadLimit / activeCount
		// Clamp between Floor and Cap
		if calculated < config.MinBitrateFloor {
			targetLimit = config.MinBitrateFloor
		} else if calculated > config.MaxBitrateCap {
			targetLimit = config.MaxBitrateCap
		} else {
			targetLimit = calculated
		}
	}

	log.Printf("Updating Jellyfin InternetStreamingBitrateLimit to: %d bps (~%.2f Mbps)",
		targetLimit, float64(targetLimit)/1000000.0)

	if err := updateJellyfinBitrateLimit(targetLimit); err != nil {
		return fmt.Errorf("failed to update Jellyfin configuration: %w", err)
	}

	return nil
}

// getActiveSessions fetches current sessions from Jellyfin API
func getActiveSessions() ([]JellyfinSession, error) {
	url := fmt.Sprintf("%s/Sessions", config.JellyfinURL)
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}

	// Authenticate via the standard Jellyfin token header
	req.Header.Set("X-MediaBrowser-Token", config.APIKey)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("Jellyfin API returned status %d: %s", resp.StatusCode, string(body))
	}

	var sessions []JellyfinSession
	if err := json.NewDecoder(resp.Body).Decode(&sessions); err != nil {
		return nil, err
	}

	return sessions, nil
}

// updateJellyfinBitrateLimit updates Jellyfin's ServerConfiguration
func updateJellyfinBitrateLimit(limitBps int64) error {
	// 1. Fetch current ServerConfiguration
	url := fmt.Sprintf("%s/System/Configuration", config.JellyfinURL)
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("X-MediaBrowser-Token", config.APIKey)
	req.Header.Set("Accept", "application/json")

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("GET configuration failed with status %d: %s", resp.StatusCode, string(body))
	}

	// We load as generic map so we don't discard any fields we don't know about
	var systemConfig map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&systemConfig); err != nil {
		return err
	}

	// 2. Modify only the InternetStreamingBitrateLimit
	systemConfig["InternetStreamingBitrateLimit"] = limitBps

	// 3. Post back the updated configuration
	updatedJSON, err := json.Marshal(systemConfig)
	if err != nil {
		return err
	}

	postReq, err := http.NewRequest("POST", url, bytes.NewBuffer(updatedJSON))
	if err != nil {
		return err
	}
	postReq.Header.Set("X-MediaBrowser-Token", config.APIKey)
	postReq.Header.Set("Content-Type", "application/json")

	postResp, err := client.Do(postReq)
	if err != nil {
		return err
	}
	defer postResp.Body.Close()

	if postResp.StatusCode != http.StatusNoContent && postResp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(postResp.Body)
		return fmt.Errorf("POST configuration failed with status %d: %s", postResp.StatusCode, string(body))
	}

	return nil
}

// Helper utilities for environment parsing
func getEnv(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func getEnvInt64(key string, fallback int64) int64 {
	if value, ok := os.LookupEnv(key); ok {
		if parsed, err := strconv.ParseInt(value, 10, 64); err == nil {
			return parsed
		}
	}
	return fallback
}

func getEnvDuration(key, fallback string) time.Duration {
	value := getEnv(key, fallback)
	if d, err := time.ParseDuration(value); err == nil {
		return d
	}
	return 15 * time.Second
}
