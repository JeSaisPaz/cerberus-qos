# Cerberus-QoS

**Cerberus-QoS** is a lightweight, Go-based companion service for Jellyfin designed to protect your upload bandwidth (perfect for Starlink connections behind CGNAT/Cloudflare Tunnels). 

It dynamically calculates and adjusts Jellyfin's internet streaming bitrate limit based on the number of active, playing streams. This forces Jellyfin's built-in transcoder to scale video quality dynamically rather than letting clients buffer or saturate your upload pipe.

---

## How it Works

1. **Webhook Listener**: Exposes an HTTP endpoint (`:8080/webhook`) that Jellyfin calls when a playback starts or stops.
2. **Session Poller**: For absolute resilience, it polls Jellyfin's `/Sessions` endpoint periodically (every 15s) to reconcile session counts in case a webhook is missed.
3. **Dynamic Bandwidth Shaper**:
   - `N` active streams: calculates `Limit = Total Upload Capacity / N`.
   - Clamps the result between a configurable **Minimum Bitrate Floor** (to ensure watchable quality) and a **Maximum Bitrate Cap** (to prevent a single user from hogging all bandwidth).
   - If 0 active streams, resets to the `MAX_BITRATE_CAP` to be ready for the next client.

---

## Configuration Variables

Configure the companion using the following environment variables:

| Variable | Description | Default |
| :--- | :--- | :--- |
| `JELLYFIN_URL` | URL of your Jellyfin server | `http://jellyfin:8096` |
| `JELLYFIN_API_KEY` | Jellyfin API Token (generated in Dashboard -> API Keys) | *Required* |
| `TOTAL_UPLOAD_LIMIT` | Your total available upload capacity in bits per second (bps) | `15000000` (15 Mbps) |
| `MIN_BITRATE_FLOOR` | Lowest bitrate allowed per stream in bps | `2500000` (2.5 Mbps) |
| `MAX_BITRATE_CAP` | Highest bitrate allowed per stream in bps | `8000000` (8 Mbps) |
| `PORT` | Listening port for webhooks | `8080` |
| `POLL_INTERVAL` | Polling interval for state synchronization | `15s` |

---

## Deployment Options

### Option A: Standalone Companion (Recommended)
If you want to keep your existing Jellyfin stack running without any modification or downtime, you can run `cerberus-qos` on its own. Since they share the external `proxy` network, they can communicate directly.

Use this `docker-compose.yml` in a separate folder:

```yaml
services:
  cerberus-qos:
    container_name: cerberus-qos
    build:
      context: .
      dockerfile: Dockerfile
    restart: unless-stopped
    environment:
      - JELLYFIN_URL=http://jellyfin:8096
      - JELLYFIN_API_KEY=YOUR_API_KEY_HERE
      - TOTAL_UPLOAD_LIMIT=15000000
      - MIN_BITRATE_FLOOR=2500000
      - MAX_BITRATE_CAP=8000000
      - PORT=8080
      - POLL_INTERVAL=15s
    networks:
      - proxy

networks:
  proxy:
    external: true
```

### Option B: Unified Stack
If you prefer to manage everything in a single compose file, replace your existing `docker-compose.yml` with the one provided in this repository, run `docker compose down` on your old Jellyfin stack, and then run `docker compose up -d` on the unified file.

---

## Jellyfin Webhook Configuration
1. Go to Jellyfin **Dashboard** -> **Plugins** -> **Catalog** and install **Webhooks**.
2. Go to **Dashboard** -> **Plugins** -> **Webhooks** -> **Add Webhook**:
   - **Name**: `Cerberus-QoS`
   - **Url**: `http://cerberus-qos:8080/webhook`
   - **Type**: Generic Destination.
3. Select the `Playback Start` and `Playback Stop` events, then click **Save**.
