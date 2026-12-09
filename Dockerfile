# syntax=docker/dockerfile:1

# ---------- Build stage ----------
FROM golang:1.25-bookworm AS build

WORKDIR /src

# Cache module downloads behind the source copy.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Static binary: no libc, no dynamic linking, fits FROM scratch.
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" \
    -o /bura-mcp ./cmd/bura-mcp

# Define the non-root user/group that the final image runs as. The group
# must exist before useradd can reference it by GID.
RUN groupadd --gid 65532 bura-mcp \
    && useradd --uid 65532 --gid 65532 --home /nonexistent \
        --shell /usr/sbin/nologin bura-mcp

# ---------- Runtime stage ----------
FROM scratch

# CA certificates (for talking to the Kubernetes API server over TLS).
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt

# Non-root user/group definitions.
COPY --from=build /etc/passwd /etc/passwd
COPY --from=build /etc/group /etc/group

COPY --from=build /bura-mcp /bura-mcp

USER 65532:65532

EXPOSE 8080

ENTRYPOINT ["/bura-mcp"]