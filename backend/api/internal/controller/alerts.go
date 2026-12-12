package controller

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"

	api "alert-engine/backend/api/codegen"
	"alert-engine/backend/api/webapi"
)

// ogen's date-time encoder uses RFC3339 without fractions. Preserve subsecond
// event times and detection cursors with the standard time.Time JSON encoder.
type alert struct {
	ID          string         `json:"alert_id"`
	RuleID      string         `json:"rule_id"`
	Symbol      string         `json:"symbol"`
	TriggeredAt time.Time      `json:"triggered_at"`
	DetectedAt  time.Time      `json:"detected_at"`
	Values      map[string]any `json:"values"`
}

func (h handler) alerts(w http.ResponseWriter, r *http.Request, login string) {
	if api.Login(login).Validate() != nil || strings.TrimSpace(login) == "" || strings.ContainsRune(login, 0) {
		fail(w, 400, "user_id must be a nonblank login.")
		return
	}
	query := r.URL.Query()
	since, err := time.Parse(time.RFC3339, query.Get("since"))
	if err != nil || len(query["since"]) != 1 {
		fail(w, 400, "Supply one since parameter with an RFC 3339 timestamp.")
		return
	}
	rows, err := h.store.ListAlerts(r.Context(), login, since.UTC())
	if err != nil {
		status, reason := classify(err)
		fail(w, status, reason)
		return
	}
	alerts := make([]alert, len(rows))
	for i, row := range rows {
		values := make(map[string]any, len(row.Indicators)+1)
		for name, value := range row.Indicators {
			values[name] = api.Decimal(value)
		}
		if row.NewsID != "" {
			values["news_id"], values["title"], values["source"] = row.NewsID, row.Title, row.Source
		} else {
			values["price"] = api.Decimal(row.Price)
		}
		alerts[i] = alert{
			ID: row.ID, RuleID: row.RuleID, Symbol: row.Symbol,
			TriggeredAt: row.TriggeredAt.UTC(), DetectedAt: row.DetectedAt.UTC(),
			Values: values,
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(map[string][]alert{"alerts": alerts}); err != nil {
		webapi.Logger(r.Context()).Warn("Could not write alert history")
	}
}
