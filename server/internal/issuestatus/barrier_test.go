package issuestatus

import (
	"slices"
	"testing"
)

func TestBarrierClosingStatusesParsesSetting(t *testing.T) {
	cases := []struct {
		name     string
		settings string
		want     []string
	}{
		{"empty", "", nil},
		{"unset", `{"co_authored_by_enabled":false}`, nil},
		{"array", `{"barrier_closing_statuses":["in_review","reviewed"]}`, []string{"in_review", "reviewed"}},
		{"empty array", `{"barrier_closing_statuses":[]}`, []string{}},
		{"not an array", `{"barrier_closing_statuses":"in_review"}`, nil},
		{"array with non-string", `{"barrier_closing_statuses":[1]}`, nil},
		{"malformed json", `{`, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BarrierClosingStatuses([]byte(tc.settings))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("BarrierClosingStatuses(%s) = %v, want %v", tc.settings, got, tc.want)
			}
		})
	}
}

func TestStatusClosesBarrier(t *testing.T) {
	settings := []byte(`{"barrier_closing_statuses":["in_review","reviewed"]}`)
	cases := []struct {
		name       string
		settings   []byte
		status     string
		category   string
		via        string
		wantClosed bool
	}{
		{"done baseline", nil, Done, CategoryDone, "manual", true},
		{"cancelled baseline", nil, Cancelled, CategoryClosed, "stage", true},
		{"custom done category", nil, "shipped", CategoryDone, "manual", true},
		{"custom closed category", nil, "dropped", CategoryClosed, "stage", true},
		{"in_progress open", nil, InProgress, CategoryStarted, "stage", false},
		{"configured stage closes", settings, InReview, CategoryStarted, "stage", true},
		{"configured custom stage closes", settings, "reviewed", CategoryStarted, "stage", true},
		{"configured manual stays open", settings, InReview, CategoryStarted, "manual", false},
		{"unconfigured stage stays open", settings, Blocked, CategoryStarted, "stage", false},
		{"unset close statuses", []byte(`{}`), InReview, CategoryStarted, "stage", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := StatusClosesBarrier(tc.settings, tc.status, tc.category, tc.via); got != tc.wantClosed {
				t.Fatalf("StatusClosesBarrier(%s, %s, %s, %s) = %v, want %v", tc.settings, tc.status, tc.category, tc.via, got, tc.wantClosed)
			}
		})
	}
}
