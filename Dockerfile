# syntax=mirror.gcr.io/docker/dockerfile:1

# Docker Hub's images through Google's mirror, mirror.gcr.io: Docker Hub refuses CI's anonymous pulls.
# Build stage: compile the static, stripped binary. CGO off so the result links
# no libc and runs on a scratch-class base; -trimpath drops host paths for a
# reproducible build. The builder runs on the native BUILDPLATFORM and Go
# cross-compiles to the requested TARGETOS/TARGETARCH (both injected by
# buildx), so a multi-arch image stays a fast native compile — no QEMU.
FROM --platform=$BUILDPLATFORM mirror.gcr.io/library/golang:1.27 AS build
WORKDIR /src

# Warm the module cache on the manifests alone, so a source-only change doesn't
# re-download dependencies.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
ARG VERSION=docker
ARG TARGETOS TARGETARCH
# The ldflag is the same one the release build uses; without it Version falls
# back to build info, which inside a COPYed source tree has no VCS stamp and
# would report "unknown" to anyone running `tunneld version` in a container.
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -trimpath \
      -ldflags "-s -w -X github.com/tunneld-it/tunneld/v1alpha1.version=${VERSION}" \
      -o /rootfs/usr/local/bin/tunneld . \
 && install -D -m 0644 LICENSE /rootfs/usr/share/licenses/tunneld/LICENSE

# The binary and its licence, one layer: another image can take it on top of
# its own, as rowdy's layers-from does, which refuses a base underneath it, and
# the GPL text travels with the binary wherever it is copied from here.
# scratch has no PATH lookup to lean on, so the entrypoint is absolute.
FROM scratch
COPY --from=build /rootfs/ /
ENTRYPOINT ["/usr/local/bin/tunneld"]
