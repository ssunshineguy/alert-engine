FROM golang:1.27@sha256:ec47ea3725fea0cc88f6de94919aef19f40f12fc1ec0e2d1b3426dbf15ecca04 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY backend/cmd/migrate/ ./backend/cmd/migrate/
COPY db/ ./db/
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -mod=readonly -trimpath -o /out/migrate ./backend/cmd/migrate

FROM scratch
COPY --from=build /out/migrate /migrate
USER 65532:65532
ENTRYPOINT ["/migrate"]
