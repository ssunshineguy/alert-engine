FROM golang:1.27@sha256:ec47ea3725fea0cc88f6de94919aef19f40f12fc1ec0e2d1b3426dbf15ecca04 AS base
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

FROM base AS cron-build
COPY backend/library/ ./backend/library/
COPY backend/daily_worker/ ./backend/daily_worker/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -tags timetzdata -o /out/daily-cron ./backend/daily_worker

FROM scratch AS daily-cron
COPY --from=cron-build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=cron-build /out/daily-cron /daily-cron
USER 65532:65532
ENTRYPOINT ["/daily-cron"]

FROM base AS news-build
COPY backend/library/marketdata/ ./backend/library/marketdata/
COPY backend/news_worker/ ./backend/news_worker/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -tags timetzdata -o /out/news-worker ./backend/news_worker

FROM scratch AS news-worker
COPY --from=news-build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=news-build /out/news-worker /news-worker
USER 65532:65532
ENTRYPOINT ["/news-worker"]

FROM base AS worker-build
COPY backend/library/ ./backend/library/
COPY backend/api/codegen/ ./backend/api/codegen/
COPY backend/stream_worker/ ./backend/stream_worker/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/rules-worker ./backend/stream_worker

FROM scratch AS rules-worker
COPY --from=worker-build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=worker-build /out/rules-worker /rules-worker
USER 65532:65532
ENTRYPOINT ["/rules-worker"]

FROM base AS build
COPY db/ ./db/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/migrate ./db/migrate

FROM scratch
COPY --from=build /out/migrate /migrate
USER 65532:65532
ENTRYPOINT ["/migrate"]
