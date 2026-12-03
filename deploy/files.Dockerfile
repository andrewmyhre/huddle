# The huddle-files broker image: the read and write broker over the project files export served by
# cmd/huddle-files. Built by the build-files step in .woodpecker.yml on every
# push to main, and locally from the repository root with:
#
#   docker build -f deploy/files.Dockerfile -t huddle-files .
#
# Stage 1 compiles a static binary; stage 2 is distroless with no shell, run
# as uid 10001 (gid 10001), a number rather than a name, so the pod's
# securityContext can prove non-root without the image's user database. It
# bakes in no credentials: HUDDLE_FILES_TOKEN arrives as container env at
# launch, and the export is a volume mounted at HUDDLE_FILES_ROOT.

FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o /out/huddle-files ./cmd/huddle-files

FROM gcr.io/distroless/static-debian12:nonroot AS runtime
COPY --from=build /out/huddle-files /usr/local/bin/huddle-files
USER 10001:10001
# The default HUDDLE_FILES_ADDR is :8081; set HUDDLE_FILES_ADDR to listen elsewhere.
EXPOSE 8081
ENTRYPOINT ["/usr/local/bin/huddle-files"]
