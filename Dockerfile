FROM alpine/helm:4.3.1 AS helm

FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS tools
COPY --from=helm /usr/bin/helm /usr/local/bin/helm

# Static build: all dependencies are pure Go, so CGO off yields a binary
# distroless-static can run. Cross-compiles without QEMU on the amd64 runner.
FROM tools AS build
ARG TARGETOS=linux
ARG TARGETARCH
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod \
    go mod download
COPY . .
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -o /infra-mail-hooks ./cmd/infra-mail-hooks

FROM gcr.io/distroless/static-debian12:nonroot
ENV NODE_ENV=production
COPY --from=build /infra-mail-hooks /infra-mail-hooks
ENTRYPOINT ["/infra-mail-hooks"]
