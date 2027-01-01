# PK95 ProxApps – one program in one container: "docker run" and it works.

# ------------------------------------------------------------------- Frontend
FROM --platform=$BUILDPLATFORM node:22-alpine AS frontend
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --no-audit --no-fund
COPY resources resources
COPY internal internal
# the styles take the fonts and blocks of PK95 Design from public/pk95
COPY public/pk95 public/pk95
COPY vite.config.js .gitignore ./
RUN npm run build

# -------------------------------------------------------------------- Program
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS program
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY internal internal
COPY catalog catalog
COPY resources/provisioning resources/provisioning
COPY public public
COPY --from=frontend /app/public/build public/build
ARG TARGETOS TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /pk95proxapps .

# -------------------------------------------------------------------- Runtime
FROM alpine:3.25

# Release version, set by CI from the git tag (v1.2.3 → 1.2.3); reported by /core/manifest.
ARG VERSION=1.0.0
# Packages fixed since the base image was made. ARG VERSION above makes every release run this anew: without it the
# build cache would keep the packages of the first build.
RUN apk upgrade --no-cache

# 82 is the www-data of the images before 2.0: their volumes belong to it, and the way back stays open.
RUN apk add --no-cache ca-certificates iputils-ping su-exec tzdata \
    && adduser -u 82 -D -S -H -G www-data www-data

COPY --from=program /pk95proxapps /usr/local/bin/pk95proxapps
COPY docker/entrypoint.sh /usr/local/bin/entrypoint
RUN chmod +x /usr/local/bin/entrypoint && mkdir -p /app/storage && chown www-data:www-data /app/storage
WORKDIR /app

LABEL org.opencontainers.image.version=$VERSION

ENV PK95PROXAPPS_VERSION=$VERSION \
    DB_DATABASE=/app/storage/database.sqlite \
    SESSION_LIFETIME=720

VOLUME ["/app/storage"]
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=20s CMD wget -qO- http://127.0.0.1:8080/up >/dev/null || exit 1
ENTRYPOINT ["entrypoint"]
