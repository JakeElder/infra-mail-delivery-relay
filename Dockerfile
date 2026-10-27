FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS tools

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
    go build -trimpath -o /infra-mail-delivery-relay ./cmd/infra-mail-delivery-relay

FROM gcr.io/distroless/static-debian12:nonroot
ENV NODE_ENV=production
COPY --from=build /infra-mail-delivery-relay /infra-mail-delivery-relay
ENTRYPOINT ["/infra-mail-delivery-relay"]
