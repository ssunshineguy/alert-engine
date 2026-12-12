// Package feed normalizes Twelve Data WebSocket quotes for the rules worker.
package feed

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/shopspring/decimal"
	"golang.org/x/net/websocket"

	"alert-engine/backend/stream_worker/internal/stream"
)

const (
	endpoint  = "wss://ws.twelvedata.com/v1/quotes/price"
	refresh   = 2 * time.Second
	heartbeat = 10 * time.Second
)

// Client shares one set of subscriptions across all active price rules.
type Client struct {
	Changes <-chan struct{}
	URL     string
	Key     string
	Logger  *slog.Logger
	Now     func() time.Time
}

type source func(context.Context) ([]string, error)
type sink func(context.Context, []stream.Tick) error

// A rejected symbol stays in the requested set with a false value until retry.
type subscriptions map[string]bool

var errNewSymbol = errors.New("new feed symbol")

// Run reconnects with the current symbols until cancellation, returning ctx.Err().
func (c Client) Run(ctx context.Context, symbols func(context.Context) ([]string, error), process func(context.Context, []stream.Tick) error) error {
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.URL == "" {
		c.URL = endpoint
	}
	cfg, err := websocket.NewConfig(c.URL, "https://twelvedata.com")
	if err != nil || c.Key == "" {
		return errors.New("invalid WebSocket configuration")
	}
	cfg.Header.Set("X-TD-APIKEY", c.Key)

	delay := refresh
	for ctx.Err() == nil {
		started := time.Now()
		active, err := c.current(ctx, symbols)
		if err == nil && len(active) != 0 {
			err = c.session(ctx, cfg, active, symbols, process)
			if errors.Is(err, errNewSymbol) {
				delay = refresh
				continue
			}
		}
		if err == nil || time.Since(started) >= heartbeat {
			delay = refresh
		}
		if err != nil && ctx.Err() == nil {
			c.Logger.Warn("Feed interrupted", "retry_ms", delay.Milliseconds())
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		case <-c.Changes:
		}
		if err != nil {
			delay = min(2*delay, 8*time.Second)
		}
	}
	return ctx.Err()
}

func (c Client) current(ctx context.Context, symbols source) (subscriptions, error) {
	// Drain before reading so a change racing with the snapshot still wakes us.
	for range len(c.Changes) {
		select {
		case <-c.Changes:
		default:
		}
	}
	ctx, cancel := context.WithTimeout(ctx, refresh)
	defer cancel()
	names, err := symbols(ctx)
	if err != nil {
		return nil, err
	}
	active := make(subscriptions)
	for _, name := range names {
		if name != "" && len(name) <= 1024 && !strings.HasPrefix(name, "EVAL:") && !strings.Contains(name, ",") {
			active[name] = true
		}
	}
	return active, nil
}

func (c Client) session(ctx context.Context, cfg *websocket.Config, active subscriptions, symbols source, process sink) error {
	dial, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, err := cfg.DialContext(dial)
	cancel()
	if err != nil {
		return err
	}
	conn.MaxPayloadBytes = 1 << 20
	ctx, stop := context.WithCancel(ctx)
	events := make(chan message)
	go receive(ctx, conn, events, c.Now)
	defer func() {
		stop()
		if err := conn.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			c.Logger.Debug("Feed shutdown deadline failed")
		}
		if err := conn.Close(); err != nil {
			c.Logger.Debug("Feed disconnected before close handshake")
		}
		for range events {
		}
	}()

	if err := update(conn, nil, active); err != nil {
		return err
	}
	c.Logger.Info("Feed connected", "symbol_count", len(active))
	poll := time.NewTicker(refresh)
	defer poll.Stop()
	ping := time.NewTicker(heartbeat)
	defer ping.Stop()
	refreshActive := func() error {
		next, err := c.current(ctx, symbols)
		if err != nil {
			c.Logger.Warn("Cannot refresh feed subscriptions")
			return nil
		}
		// A poll can win the select just before the change notification.
		if c.Changes != nil {
			for symbol := range next {
				if _, known := active[symbol]; !known {
					return errNewSymbol
				}
			}
		}
		if len(next) > 0 {
			if err := update(conn, active, next); err != nil {
				return err
			}
		}
		active = next
		return nil
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.Changes:
			if err := refreshActive(); err != nil || len(active) == 0 {
				return err
			}
		case <-poll.C:
			if err := refreshActive(); err != nil || len(active) == 0 {
				return err
			}
		case <-ping.C:
			if err := send(conn, "heartbeat", nil); err != nil {
				return err
			}
		case msg, ok := <-events:
			if !ok {
				return errors.New("feed read failed")
			}
			if msg.Event == "subscribe-status" && msg.Status != "ok" {
				c.Logger.Warn("Feed subscription rejected", "failed_count", len(msg.Fails))
				if len(msg.Fails) == 0 {
					return errors.New("subscription rejected without symbol details")
				}
				for _, failure := range msg.Fails {
					if _, requested := active[failure.Symbol]; requested {
						active[failure.Symbol] = false
					}
				}
			}
			if msg.Event != "price" || !active[msg.Symbol] {
				continue
			}
			err := msg.deliver(ctx, process)
			switch {
			case errors.Is(err, stream.ErrInvalid), errors.Is(err, stream.ErrOrder):
				c.Logger.Warn("Discarded invalid or late feed quote")
			case err != nil:
				c.Logger.Warn("Feed quote processing failed")
				return err
			}
		}
	}
}

func receive(ctx context.Context, conn *websocket.Conn, out chan<- message, now func() time.Time) {
	defer close(out)
	for ctx.Err() == nil {
		var raw []byte
		if conn.SetReadDeadline(time.Now().Add(2*heartbeat)) != nil || websocket.Message.Receive(conn, &raw) != nil {
			return
		}
		msg := message{receivedAt: now().UTC()}
		if json.Unmarshal(raw, &msg) != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case out <- msg:
		}
	}
}

func update(conn *websocket.Conn, before, after subscriptions) error {
	if removed := difference(before, after); len(removed) != 0 {
		if err := sendSymbols(conn, "unsubscribe", removed); err != nil {
			return err
		}
	}
	if added := difference(after, before); len(added) != 0 {
		return sendSymbols(conn, "subscribe", added)
	}
	return nil
}

func difference(want, have subscriptions) []string {
	var names []string
	for name, subscribed := range want {
		if subscribed && !have[name] {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func sendSymbols(conn *websocket.Conn, action string, names []string) error {
	// Keep each command below 1 MB even for six-byte JSON escapes.
	const maxBytes = (1_000_000 - 128) / 6
	size, start := 0, 0
	for i, name := range names {
		if size+len(name)+1 > maxBytes {
			if err := send(conn, action, names[start:i]); err != nil {
				return err
			}
			start, size = i, 0
		}
		size += len(name) + 1
	}
	return send(conn, action, names[start:])
}

func send(conn *websocket.Conn, action string, names []string) error {
	event := map[string]any{"action": action}
	if len(names) != 0 {
		event["params"] = map[string]string{"symbols": strings.Join(names, ",")}
	}
	if err := conn.SetWriteDeadline(time.Now().Add(refresh)); err != nil {
		return err
	}
	if err := websocket.JSON.Send(conn, event); err != nil {
		return err
	}
	// The reader may need to reply to a WebSocket ping before the next heartbeat.
	return conn.SetWriteDeadline(time.Now().Add(2 * heartbeat))
}

type message struct {
	Event      string
	Status     string
	Fails      []struct{ Symbol string }
	Symbol     string
	Timestamp  *int64
	Price      json.Number
	receivedAt time.Time
}

func (m message) deliver(ctx context.Context, process sink) error {
	if m.Timestamp == nil || *m.Timestamp < 0 || *m.Timestamp > 253402300799 || len(m.Price) > 256 {
		return stream.ErrInvalid
	}
	price, err := decimal.NewFromString(m.Price.String())
	if err != nil || price.Exponent() < -1000 || price.Exponent() > 1000 {
		return stream.ErrInvalid
	}
	tick := stream.Tick{
		Symbol: m.Symbol, Price: price,
		Timestamp: time.Unix(*m.Timestamp, 0).UTC(), ReceivedAt: m.receivedAt,
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	for delay := 100 * time.Millisecond; ctx.Err() == nil; delay = min(delay*2, time.Second) {
		err := process(ctx, []stream.Tick{tick})
		if !errors.Is(err, stream.ErrRetry) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return ctx.Err()
}
