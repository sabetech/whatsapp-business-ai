# Builds the server as a small, non-root container image.
#   docker build --platform linux/arm64 -t opk-whatsapp-ai .
FROM --platform=$BUILDPLATFORM golang:1.25-bookworm AS build
ARG TARGETOS TARGETARCH
# Shown on the dashboard: --build-arg VERSION=$(git rev-parse --short HEAD)
ARG VERSION=dev
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o /out/server ./cmd/server

# distroless/static has CA certificates and time zone data, and no shell.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/server /server
ENV LISTEN_HOST=0.0.0.0 PORT=8085 GIN_MODE=release
EXPOSE 8085
USER nonroot:nonroot
ENTRYPOINT ["/server"]
