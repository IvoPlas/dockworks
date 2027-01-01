# Docker API filter for the host-job CI runners (agent-team#61). Go, built and tested inside Docker:
# the build fails when a test fails, so the rule table in the image always passes its own deny matrix.
# The builder image is pinned by digest (golang:1.25-alpine); the dependencies by go.sum.
FROM golang:1.25-alpine@sha256:1ae0735f00daffa3aaf1363a5184c0d2dc55c78e3db4ec70241cdac97bf84b59 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY *.go ./
RUN test -z "$(gofmt -l .)" && go vet ./... && go test -count=1 ./...
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /docker-filter .

# Nothing else in the image: no shell, no package manager, no certificates. Root inside the container is
# needed to reach the Docker socket; the compose service drops every capability and makes the root file system read-only.
FROM scratch
COPY --from=build /docker-filter /docker-filter
USER 0:0
ENTRYPOINT ["/docker-filter"]
