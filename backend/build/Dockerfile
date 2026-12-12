FROM golang:1.27@sha256:ec47ea3725fea0cc88f6de94919aef19f40f12fc1ec0e2d1b3426dbf15ecca04 AS base
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

FROM base AS cron-build
COPY backend/cmd/daily-cron/ ./backend/cmd/daily-cron/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -tags timetzdata -o /out/daily-cron ./backend/cmd/daily-cron

FROM scratch AS daily-cron
COPY --from=cron-build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=cron-build /out/daily-cron /daily-cron
USER 65532:65532
ENTRYPOINT ["/daily-cron"]

FROM base AS build
COPY backend/cmd/migrate/ ./backend/cmd/migrate/
COPY db/ ./db/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/migrate ./backend/cmd/migrate

FROM scratch
COPY --from=build /out/migrate /migrate
USER 65532:65532
ENTRYPOINT ["/migrate"]
