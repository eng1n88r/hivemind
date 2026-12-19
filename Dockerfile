# --- build stage ------------------------------------------------------------
FROM golang:1.26-alpine AS build
WORKDIR /build

# Cache module downloads.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# Pure-Go SQLite (modernc) → CGO disabled → fully static binary.
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /hivemind ./src

# Cross-compile the agent binaries the one-liner installer serves at /bin/…
RUN mkdir -p /opt/hivemind/bin && \
    for p in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64; do \
      os=${p%/*}; arch=${p#*/}; ext=""; \
      [ "$os" = "windows" ] && ext=".exe"; \
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch \
        go build -trimpath -ldflags "-s -w" -o /opt/hivemind/bin/hivemind-$os-$arch$ext ./src || exit 1; \
    done

# --- runtime stage ----------------------------------------------------------
FROM alpine:3.24
RUN apk add --no-cache ca-certificates tzdata wget \
 && adduser -D -u 10001 app \
 && mkdir -p /data && chown app:app /data

COPY --from=build /hivemind /usr/local/bin/hivemind
COPY --from=build /opt/hivemind/bin /opt/hivemind/bin

USER app
ENV PORT=7833 DATA_DIR=/data BIN_DIR=/opt/hivemind/bin
EXPOSE 7833
VOLUME /data

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s \
  CMD wget -qO- http://127.0.0.1:7833/api/health >/dev/null 2>&1 || exit 1

ENTRYPOINT ["hivemind"]
CMD ["serve"]
