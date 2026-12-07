# Fieldline: one static Go binary with the Vite build embedded.

FROM node:22-alpine AS web
WORKDIR /src
COPY package.json package-lock.json vite.config.js ./
RUN npm ci
COPY web ./web
RUN npm run build

FROM golang:1.27-alpine AS app
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /fieldline ./cmd/fieldline

FROM alpine:3.22
RUN apk add --no-cache ca-certificates tzdata
COPY --from=app /fieldline /usr/local/bin/fieldline
# Mount a volume here: the SQLite database and uploaded files live in it.
# TZ sets when the morning Telegram reminders go out; stored times stay UTC.
ENV HOST=0.0.0.0 PORT=8080 DATABASE_PATH=/data/fieldline.db FILES_DIR=/data/files TZ=Asia/Kolkata
EXPOSE 8080
CMD ["sh", "-c", "fieldline migrate && exec fieldline serve"]
