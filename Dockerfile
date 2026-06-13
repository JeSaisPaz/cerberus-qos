# Build Stage
FROM golang:1.21-alpine AS builder

WORKDIR /app

# Copy the source code
COPY main.go ./

# Build a statically linked Go binary
RUN CGO_ENABLED=0 GOOS=linux go build -ldflags="-s -w" -o cerberus-qos main.go

# Final stage
FROM alpine:latest

# Install CA certificates in case we communicate with Jellyfin over HTTPS
RUN apk --no-cache add ca-certificates

WORKDIR /app

# Copy the binary from the builder stage
COPY --from=builder /app/cerberus-qos .

# Run the app
EXPOSE 8080
ENTRYPOINT ["./cerberus-qos"]
