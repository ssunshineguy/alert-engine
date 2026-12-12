package scheduler

import (
	"testing"
	"time"
)

func TestDailyWindow(t *testing.T) {
	dates := []string{"2026-12-10", "2026-12-11", "2026-12-14", "2026-12-15"}
	for _, tc := range []struct {
		previous, cutoff, want string
		days                   int
	}{
		{"2026-12-11", "2026-12-14", "2026-12-14", 1},
		{"2026-12-10", "2026-12-15", "2026-12-15", 3},
		{"2026-12-10", "2026-12-13", "2026-12-11", 1},
		{"2026-12-14", "2026-12-14", "", 0},
		{"2026-12-15", "2026-12-17", "", 0},
		{"2026-12-01", "2026-12-15", "2026-12-15", 14},
		{"2000-01-01", "2026-12-15", time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, 4999).Format(time.DateOnly), 4999},
	} {
		end, days, err := window(dates, tc.previous, tc.cutoff)
		if err != nil || end != tc.want || days != tc.days {
			t.Errorf("%s to %s: got %q, %d, %v", tc.previous, tc.cutoff, end, days, err)
		}
	}
}

func TestDailyActivation(t *testing.T) {
	j := refresh{ny: newYork(t)}
	for _, tc := range []struct {
		at       string
		currency bool
		want     string
	}{
		{"2026-12-11T20:59:59Z", false, "2026-12-10"},
		{"2026-12-11T21:00:00Z", false, "2026-12-11"},
		{"2026-12-13T21:00:00Z", false, "2026-12-11"},
		{"2026-12-11T23:59:59Z", true, "2026-12-10"},
		{"2026-12-12T00:00:00Z", true, "2026-12-11"},
	} {
		at, err := time.Parse(time.RFC3339, tc.at)
		if err != nil {
			t.Fatal(err)
		}
		r := dailyRule{created: at}
		if got := j.after(r, tc.currency); got != tc.want {
			t.Errorf("%s: last closed %s, want %s", tc.at, got, tc.want)
		}
		r.last = "2026-12-14"
		if got := j.after(r, tc.currency); got != r.last {
			t.Errorf("cursor lost: %s", got)
		}
	}
	j.schedule = marketDay{date: "2026-12-11", close: time.Date(2026, 12, 11, 13, 0, 0, 0, j.ny)}
	for _, tc := range []struct {
		date     string
		currency bool
		want     string
	}{
		{"2026-12-11", true, "2026-12-12T00:00:00Z"},
		{"2026-12-11", false, "2026-12-11T18:00:00Z"},
		{"2026-11-27", false, "2026-11-27T18:00:00Z"},
		{"2026-07-07", false, "2026-07-07T20:00:00Z"},
	} {
		at, err := j.closeTime(tc.date, tc.currency)
		if err != nil || at.Format(time.RFC3339) != tc.want {
			t.Errorf("%s closed %v, %v", tc.date, at, err)
		}
	}
}

func TestSundayForexActivation(t *testing.T) {
	dates := []string{"2026-12-10", "2026-12-11", "2026-12-14"}
	sunday := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	previous, err := initialBoundary(dates, currencyDate(sunday))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cutoff, end string
		days        int
	}{
		{"2026-12-12", "2026-12-11", 1},
		{"2026-12-14", "2026-12-14", 2},
	} {
		end, days, err := window(dates, previous, tc.cutoff)
		if err != nil || end != tc.end || days != tc.days {
			t.Fatalf("activation: %s %d %v", end, days, err)
		}
	}
}
