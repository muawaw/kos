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

ENV TZ=Asia/Jakarta
WORKDIR /app
COPY --from=builder /out/kosan /app/kosan
RUN mkdir -p /app/data && chown -R kosan:kosan /app

USER kosan
EXPOSE 8080
ENTRYPOINT ["/app/kosan"]
