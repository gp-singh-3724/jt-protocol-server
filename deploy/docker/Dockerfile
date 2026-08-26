# One image for every component.
#
# `jt` is a single binary with a subcommand per component, so there is one
# image, one build, and one thing to scan for vulnerabilities. Which component
# a container is, is a matter of its arguments.

# --- build ------------------------------------------------------------------
FROM golang:1.26-bookworm AS build

WORKDIR /src

# Dependencies first, so an edit to the source does not re-download the module
# cache on every build.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

ARG VERSION=dev
# CGO off makes the binary static, which is what lets the runtime stage be
# distroless static rather than a distribution with a libc in it.
ENV CGO_ENABLED=0
RUN go build -trimpath \
      -ldflags "-s -w -X main.version=${VERSION}" \
      -o /out/jt ./cmd/jt

# --- runtime ----------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot

# Certificates come from the base image; nothing else is needed. No shell, no
# package manager, and nothing to exec into — which is the point, and is also
# why the wire log and the console exist.
COPY --from=build /out/jt /usr/local/bin/jt

USER nonroot:nonroot
WORKDIR /var/lib/jt

# JT/T 808 control, JT/T 1078 media, WHEP signalling, API, console.
EXPOSE 7611 7800 8090 8080 8081

ENTRYPOINT ["/usr/local/bin/jt"]
CMD ["help"]
