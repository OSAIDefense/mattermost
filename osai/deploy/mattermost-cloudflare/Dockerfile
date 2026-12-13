FROM docker.io/library/golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS builder
COPY start.go /src/start.go
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /start /src/start.go

FROM docker.io/mattermost/mattermost-team-edition:11.7.16@sha256:b463d9b3ff2a0905d801d49a5b5c654ec57c45b3dac3f212e00c8dfd12bed207
COPY --from=builder /start /mattermost/bin/osai-start
COPY --chmod=0644 release/*.tar.gz release/*.sig /mattermost/prepackaged_plugins/
COPY --chmod=0644 release/osai-plugins.asc /mattermost/config/osai-plugins.asc
ENTRYPOINT ["/mattermost/bin/osai-start"]
CMD []
