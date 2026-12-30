# syntax=docker/dockerfile:1
FROM node:22-alpine AS web
WORKDIR /web
COPY web/package.json web/package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY web/ ./
RUN npm run build

FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY . .
COPY --from=web /web/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/magic-bot ./cmd/magic-bot

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata \
    && addgroup -S app && adduser -S -G app app
WORKDIR /app
COPY --from=build /out/magic-bot /usr/local/bin/magic-bot
COPY config.example.json /app/config.example.json
RUN mkdir -p /app/data && chown -R app:app /app
USER app
EXPOSE 8765 8766
ENTRYPOINT ["magic-bot"]
CMD ["-config", "/app/config.json"]
