# Stage 1: Build static Go binary
FROM golang:alpine AS builder
ENV GOTOOLCHAIN=auto
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/kosan ./cmd/server

# Stage 2: Minimal runtime with Tesseract OCR (id+en) and WIB timezone
FROM alpine:3.21
RUN apk add --no-cache ca-certificates tzdata tesseract-ocr tesseract-ocr-data-ind \
    && adduser -D -u 10001 kosan

ENV TZ=Asia/Jakarta \
    APP_ADDR=:8080 \
    DATA_DIR=/app/data
WORKDIR /app
COPY --from=builder /out/kosan /app/kosan
RUN mkdir -p /app/data && chown -R kosan:kosan /app

USER kosan
EXPOSE 8080
VOLUME ["/app/data"]
HEALTHCHECK --interval=30s --timeout=5s --retries=3 \
    CMD wget -qO- http://127.0.0.1:8080/manifest.json >/dev/null || exit 1
ENTRYPOINT ["/app/kosan"]
