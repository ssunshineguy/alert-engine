# Generate the Alert Engine API

Run the commands from the repository root with Go 1.27 and Redocly CLI 2.78.0.
The `go.mod` tool directive selects ogen v1.27.0.

- Edit `backend/api/spec/openapi.yaml` and its path and component files.
- Run `make gen` to lint the sources, bundle them into `backend/api/bundle/openapi.yaml`
  and regenerate the Go client, server and types in `backend/api/codegen/`.
  The generator settings live in `backend/build/openapi/`.
- Run `go build -mod=readonly ./...` to compile the generated package with the module.
- Run `make api-docs` to produce the local Redoc page and a copy of the bundled YAML
  under `.local/api-docs/`. Serve only that directory when previewing the documentation.

Keep the source, bundle and generated Go package in sync. The `WebAPIHandler`
interface groups user and catalog operations. Only the Rules Worker implements
`RulesWorkerHandler`. The frontend proxy routes `POST /eval/ticks` to that worker,
where batches and WebSocket quotes use the same processor.
