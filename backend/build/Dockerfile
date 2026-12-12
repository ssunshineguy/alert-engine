FROM golang:1.27@sha256:ec47ea3725fea0cc88f6de94919aef19f40f12fc1ec0e2d1b3426dbf15ecca04 AS base
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

FROM base AS cron-build
COPY backend/app/daily/ ./backend/app/daily/
COPY backend/app/stream/condition/ ./backend/app/stream/condition/
COPY backend/cmd/daily-cron/ ./backend/cmd/daily-cron/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -tags timetzdata -o /out/daily-cron ./backend/cmd/daily-cron

FROM scratch AS daily-cron
COPY --from=cron-build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=cron-build /out/daily-cron /daily-cron
USER 65532:65532
ENTRYPOINT ["/daily-cron"]

FROM base AS news-build
COPY backend/app/news/ ./backend/app/news/
COPY backend/app/daily/ ./backend/app/daily/
COPY backend/app/stream/condition/ ./backend/app/stream/condition/
COPY backend/cmd/news-worker/ ./backend/cmd/news-worker/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -tags timetzdata -o /out/news-worker ./backend/cmd/news-worker

FROM scratch AS news-worker
COPY --from=news-build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=news-build /out/news-worker /news-worker
USER 65532:65532
ENTRYPOINT ["/news-worker"]

FROM base AS worker-build
COPY backend/app/daily/ ./backend/app/daily/
COPY backend/api/codegen/ ./backend/api/codegen/
COPY backend/app/stream/ ./backend/app/stream/
COPY backend/cmd/rules-worker/ ./backend/cmd/rules-worker/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/rules-worker ./backend/cmd/rules-worker

FROM scratch AS rules-worker
COPY --from=worker-build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=worker-build /out/rules-worker /rules-worker
USER 65532:65532
ENTRYPOINT ["/rules-worker"]

FROM base AS build
COPY backend/cmd/migrate/ ./backend/cmd/migrate/
COPY db/ ./db/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/migrate ./backend/cmd/migrate

FROM scratch
COPY --from=build /out/migrate /migrate
USER 65532:65532
ENTRYPOINT ["/migrate"]
