# Alert Engine

Build alerts for live prices, technical indicators, fundamentals and press releases. Test daily rules on historical candles and review alerts for each symbol.

[Try Alert Engine live](https://sunshineguy.tech/hackaton/). Pick a disposable login. Anyone who knows it can view your alerts and edit your rules.

## Run locally

Install Docker with Compose v2, Make, Bash and OpenSSL. Start Docker and run these commands from the repository root.

**Full engine.** Save your [Twelve Data API key](https://twelvedata.com/) in a private file outside the repository. The file should contain only the key on one line. Set the path to your file and start the stack.

```sh
export TWELVE_DATA_KEY_FILE="$HOME/.config/twelvedata/key"
make up
```

Open [the web app](http://localhost:18084) and choose a login. The same address serves as the base URL for the [HTTP API](backend/api/bundle/openapi.yaml), including public `POST /eval/ticks`. Compose starts PostgreSQL, runs migrations and starts the API, web app and three workers.

**Without a key.** Run `make frontend-up` to explore the editor, manage rules and review stored alerts. This starts PostgreSQL, migrations, the API and the web app. It skips the workers, so there are no live updates or evaluation ticks. Backtests need cached data when the API has no key.

**Stop or switch modes.** Run `make down` first. The PostgreSQL volume survives shutdown.

## Hackathon levels

We implemented features for all nine [levels](https://github.com/twelvedata/hackathon-backend#levels). We passed 41/41 public checks (excluding reachability) on `1776748` using the [organizers’ test runner and reference data](https://github.com/twelvedata/hackathon-backend/tree/main/evals) with local REST and WebSocket simulators. All 8 validation and 5 rule management cases passed.

| Level | What works | Evidence and limits |
| --- | --- | --- |
| 1. Daily data | Backtests over closed trading days with price, indicators and nested conditions | 13/13 public cases passed. |
| 2. Stream | WebSocket quotes and per-symbol price rules | 9/9 public checks passed on the simulator. On the VM, a live rule fired once each for BTC/USD and EUR/USD. |
| 3. Restart | Persistent state and automatic resubscription | 3/3 public checks passed after `SIGKILL` of the stream worker. A new rule fired within 30 seconds. |
| 4. Stream indicators | SMA, EMA, RSI, MACD, Bollinger Bands and ROC on 1-minute, 5-minute and hourly candles | On `765ee30`, all 6,000 local calculations on closed BTC/USD and EUR/USD candles matched Twelve Data within 0.5% (max error 0.047%). |
| 5. Stream at scale | Per-symbol indexes and bounded queues | All 525,000 expected WebSocket alerts matched. A late polling start made warm-up visibility inconclusive. |
| 6. Fundamentals | Nested fields and array indexes. Each backtest uses one current snapshot across all dates. | 3/3 public cases passed. |
| 7. Daily data at scale | Parallel refresh with a shared credit budget | All 2,100 simulated instruments refreshed within the minute-by-minute credit limit. |
| 8. News and earnings | Press release alerts and daily earnings comparisons | Earnings cases passed. Live press release delivery remains unverified. |
| 9. UI | Rule builder, active rules, backtests and alert history | 6/6 frontend tests passed. |

### Load and recovery checks

Local Docker tests used PostgreSQL and simulated Twelve Data feeds. Load and initial data import ran on `21060c6` with 12 CPUs and 7.75 GiB shared across containers. Recovery ran on `1776748` (same tree as `765ee30`).

| Check | Workload | Result |
| --- | --- | --- |
| Alert correctness | 300 users, 12,000 price rules, 2,000 symbols, 422,000 ticks across both inputs | All 633,000 expected alerts, no extras or duplicates. |
| WebSocket | Six runs, 350,000 ticks. 2,000 ticks/s for 75 s and 10,000/s for 9 s | Detection p99 was 0.96 ms and 1.17 ms respectively. Sampled PostgreSQL visibility p99 was 177 ms and 146 ms with 100 ms polling. |
| `POST /eval/ticks` | 420 requests, 72,000 ticks in short bursts | All accepted counts matched. Peak throughput was 18,941 ticks/s with five clients and 100 ticks per request. Response p99 was 44.26 ms at that rate. |
| Initial daily data import | 2,100 symbols without cached candles, 31 candles each, 210 stale earnings snapshots | After a simulated 429, requests resumed the next UTC minute. Peak was 610 requests/min. The import took about 5½ minutes including retries after 67 I/O errors. Restarts reuse up-to-date candle windows from PostgreSQL. |
| Cached backtests | 2,100 queries over 30 days, 20 clients | All results matched. Response p99 was 21.88 ms. |
| Two `kill -9` restarts | Stream worker, 200 symbols, 1,600 rules, simulated one-minute gap and exhausted REST quota | 200 price alerts fired immediately. After the second restart and quota reset, replay produced all 1,200 deferred indicator alerts exactly once without new ticks. |

Recovery used 200 REST requests, or none in a separate test with the missing candle in PostgreSQL. Quota exhaustion can delay alerts beyond 30 seconds. Replay covers persisted ticks only.

## Architecture

![Alert Engine architecture showing the web app, API, workers, PostgreSQL and Twelve Data](docs/architecture.png)

| Component | Responsibility |
| --- | --- |
| Web Admin (`frontend`) | Lets you build rules, run backtests and review alerts. It forwards requests to the API and sends test ticks to the stream worker. |
| API (`api`) | Manages rules, serves instrument and metric catalogs, runs backtests and returns alert history. Backtests can fetch missing data from Twelve Data. |
| Stream Worker (`rules-worker`) | Receives quotes over a Twelve Data WebSocket, evaluates live rules for each symbol and saves alerts. |
| Daily Worker (`daily-cron`) | Fetches closed daily candles from Twelve Data, loads indicator values and fundamentals, evaluates daily rules and saves alerts. |
| News Worker (`news-worker`) | Polls Twelve Data for press releases on subscribed symbols and records alerts for new items. |
| PostgreSQL (`postgres`) | Stores rules, candles, evaluation state and alert history. The `migrate` job applies schema changes at startup. |

Combine comparisons with `all` (AND) or `any` (OR). You can nest groups. Keep intraday indicators separate from daily indicators and fundamental fields. A news rule stands on its own. See the [OpenAPI specification](backend/api/bundle/openapi.yaml) for operators, constraints and examples.

## How a tick finds its rules

The stream worker processes ticks in order for each symbol. Each symbol has its own in-memory index. When its rules change, the worker rebuilds that index and checks the full set for that symbol on the next tick.

For example, if the price rises from 99 to 101, the worker looks up thresholds in that range in a B-tree. For comparisons such as price versus a moving average, it tracks which rules depend on each input. A change to either input selects the rule. Indicator values change only when a candle closes. The worker combines candidate rule IDs, checks each complete condition once and revisits a matched crossing on the next tick so it can reset.

WebSocket quotes and public `POST /eval/ticks` requests use the same evaluation logic. Stream alerts preserve the provider or submitted tick timestamp in `triggered_at`. The worker records when it detected the match in `detected_at`. Symbols prefixed with `EVAL:` use only submitted ticks. They skip WebSocket subscriptions and historical warm-up. Their clock advances with the timestamps in the request.

## How we prevent duplicate alerts

A stream or daily rule tracks its last result separately for each symbol. An initial match fires once. Further matches are silent until the condition becomes false and then true again. For example, `price > 100` fires at 101 and 103 in the sequence `99 → 101 → 102 → 98 → 103`.

- **Stream.** PostgreSQL commits the symbol checkpoint, candles and alerts in one transaction. After a restart, the worker restores the last committed state, including the previous price and rule results.
- **Daily.** Each rule and symbol has a last processed date and match result. One SQL statement saves the new date, match result and alerts. If another run has already advanced the date, the statement skips the insert.
- **News.** A unique constraint on `(rule_id, news_id)` prevents a second alert when the same release appears on another page or under another symbol.

## How we spend Twelve Data credits

The API and all three workers share a PostgreSQL counter capped at 610 REST requests per UTC minute. Each request reserves one credit before it leaves the engine. This includes candle and indicator requests, fundamental data, trading schedules, stream warm-up and each page of press releases. A provider `429` marks the minute as exhausted. New reservations resume at the next minute boundary.

The daily worker can process up to 600 symbols concurrently. Each symbol may require several requests, so concurrency and credits are separate limits. It reuses stored candles and indicator values. The API and workers reuse fundamental responses for up to 24 hours per symbol and endpoint. The stream worker warms up live indicators from `/time_series`, then builds intraday candles from ticks and updates indicators locally.
