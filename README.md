# Alert Engine

Create price alerts for one or more symbols, track live quotes, or backtest a rule on closed daily candles.

[Try Alert Engine live](https://sunshineguy.tech/hackaton/). Pick a disposable login. Anyone who knows it can view your alerts and edit your rules.

## Architecture

![Alert Engine architecture showing the web app, API, workers, PostgreSQL and Twelve Data](docs/architecture.png)

| Component | Responsibility |
| --- | --- |
| Web Admin (`frontend`) | Lets you build rules, run backtests and review alerts. It forwards requests to the API and sends test ticks to the stream worker. |
| API (`api`) | Manages rules, lists instruments and metrics, runs backtests and returns alert history. |
| Stream Worker (`rules-worker`) | Receives quotes over a Twelve Data WebSocket, evaluates live rules for each symbol and saves alerts. |
| Daily Worker (`daily-cron`) | Fetches closed daily candles from Twelve Data, calculates indicators, evaluates daily rules and saves alerts. |
| PostgreSQL (`postgres`) | Stores rules, candles, evaluation state and alert history. The `migrate` job applies schema changes at startup. |

Combine comparisons with `all` (AND) or `any` (OR). You can nest groups. Each symbol triggers an alert when its rule becomes true. The rule must become false before it can fire again for that symbol. See the [OpenAPI specification](backend/api/bundle/openapi.yaml) for operators, constraints and examples.

## Run locally

Install Docker with Compose v2 or later, Make, Bash and OpenSSL. Start Docker and run the commands from the repository root.

### Without a Twelve Data key

To explore the rule editor, run the following command and open [http://localhost:18084](http://localhost:18084). Choose a login to get started.

```sh
make frontend-up
```

Choose one command depending on which services you need. None of these commands starts a worker.

| Command | What starts |
| --- | --- |
| `make frontend-up` | Web app, API and PostgreSQL. You can manage rules and view saved alerts. |
| `make api-up` | [API](http://localhost:18083) and PostgreSQL, without the web app. |
| `make db-migrate` | PostgreSQL, then a one-off job that applies pending migrations. |
| `make db-up` | PostgreSQL only, on `127.0.0.1:15433`. Skips the migration job. |

### Set up the Twelve Data API key

Both workers need a key. Skip this step if you only want to explore the web app without live or daily updates.

1. Sign in or create an account at [Twelve Data](https://twelvedata.com/). Copy your API key from your dashboard ([Twelve Data quickstart](https://twelvedata.com/docs/introduction/libraries)).
2. Create a private file outside the repository and open it in a text editor. If you already have a key file, skip steps 2 and 3.

   ```sh
   mkdir -p "$HOME/.tokens"
   (umask 077 && touch "$HOME/.tokens/twelwedata")
   chmod 600 "$HOME/.tokens/twelwedata"
   nano "$HOME/.tokens/twelwedata"
   ```

3. Paste only the key on a single line, without quotes or a variable name. In nano, press Ctrl+O, Enter, then Ctrl+X.

The [Makefile](Makefile) uses `~/.tokens/twelwedata` by default (spelled with a **w**). No export is needed for this path.

**Custom path.** If your key is elsewhere, set `TWELVE_DATA_KEY_FILE` to the file path in each new shell. Replace the example path with your own.

```sh
export TWELVE_DATA_KEY_FILE="$HOME/.config/twelvedata/key"
```

### Start with market data

From the repository root, run the following command to start the full stack. It checks that the key file is readable and nonempty before starting the services. To run just the file check without contacting Twelve Data, use `make check-daily-key`.

```sh
make up
```

For a smaller setup, run one of these commands instead.

| Command | What starts alongside PostgreSQL |
| --- | --- |
| `make frontend-up rules-worker` | Web app, API and live price alerts. |
| `make frontend-up daily-cron` | Web app, API and daily candle alerts. |
| `make rules-worker` | Stream worker only. |
| `make daily-cron` | Daily worker only. |

The API and workers run migrations automatically before they start.

### Stop or switch modes

Starting a smaller setup leaves previously started services running. To switch modes, stop the current setup first, then run the new command. This keeps the PostgreSQL data volume.

```sh
make down
```

## Repository layout

```text
.
├── Makefile                    # Local startup, tests and code generation
├── compose.yaml                # Services, dependencies, ports and volumes
├── go.mod                      # Go module and dependencies
├── backend/
│   ├── cmd/                    # Executable entry points
│   │   ├── api/                # HTTP API server
│   │   ├── rules-worker/       # Live quote processing
│   │   ├── daily-cron/         # Daily refresh and rule evaluation
│   │   └── migrate/            # Database migration runner
│   ├── app/
│   │   ├── webapi/             # Request handlers and database queries
│   │   ├── stream/             # Quote feed, conditions and live rule state
│   │   └── daily/              # Trading calendar, candles and backtests
│   ├── api/
│   │   ├── spec/               # OpenAPI source files
│   │   ├── bundle/openapi.yaml # Combined API specification
│   │   └── codegen/            # Generated Go bindings
│   ├── build/                  # Dockerfiles and OpenAPI tooling config
│   └── scripts/                # Local database setup and schema export
├── frontend/
│   ├── server.mjs              # Static file server and request proxy
│   └── public/
│       ├── index.html          # Web app entry point
│       ├── styles.css          # Styles
│       └── src/                # Rule editor, API client and alert history
├── db/
│   ├── init/                   # PostgreSQL bootstrap and role grants
│   ├── migrations/             # Ordered SQL migrations
│   ├── schema/                 # Schema snapshots
│   └── tests/                  # Schema and access checks
├── docs/architecture.png       # Architecture diagram
├── scripts/                    # Development and test utilities
└── ai/                         # Agent rules, skills and review checks
```
