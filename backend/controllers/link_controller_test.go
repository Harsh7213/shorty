package controllers

import (
	"net/http/httptest"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/Harsh7213/shorty/db"
)

func TestLoadOrganizationSummary(t *testing.T) {
	sqlDB, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	previousDB := db.DB
	db.DB = sqlDB
	t.Setenv("DOMAIN", "https://short.example/")
	t.Cleanup(func() {
		db.DB = previousDB
		sqlDB.Close()
	})

	mock.ExpectQuery("WITH link_clicks AS MATERIALIZED").
		WithArgs(int64(42)).
		WillReturnRows(sqlmock.NewRows([]string{
			"total_links", "total_clicks", "active_links",
			"id", "short_url_code", "top_clicks",
		}).
			AddRow(120, 4500, 75, 9, "top1", 900).
			AddRow(120, 4500, 75, 4, "top2", 800))

	summary, err := loadOrganizationSummary(httptest.NewRequest("GET", "/", nil).Context(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if summary.TotalLinks != 120 || summary.TotalClicks != 4500 || summary.ActiveLinks != 75 {
		t.Errorf("summary totals = (%d links, %d clicks, %d active), want (120, 4500, 75)",
			summary.TotalLinks, summary.TotalClicks, summary.ActiveLinks)
	}
	if len(summary.TopLinks) != 2 {
		t.Fatalf("got %d top links, want 2", len(summary.TopLinks))
	}
	if summary.TopLinks[0].ShortURL != "https://short.example/top1" || summary.TopLinks[0].TotalClicks != 900 {
		t.Errorf("first top link = %+v, want top1 with 900 clicks", summary.TopLinks[0])
	}
	if summary.TopLinks[1].ShortURL != "https://short.example/top2" || summary.TopLinks[1].TotalClicks != 800 {
		t.Errorf("second top link = %+v, want top2 with 800 clicks", summary.TopLinks[1])
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Errorf("unmet database expectations: %v", err)
	}
}

func TestParseOrganizationLinksPagination(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		wantLimit  int
		wantOffset int64
		wantError  bool
	}{
		{name: "defaults", wantLimit: defaultOrganizationLinksPageSize},
		{name: "custom page", query: "limit=25&offset=50", wantLimit: 25, wantOffset: 50},
		{name: "caps page size", query: "limit=500", wantLimit: maxOrganizationLinksPageSize},
		{name: "rejects zero limit", query: "limit=0", wantError: true},
		{name: "rejects invalid limit", query: "limit=nope", wantError: true},
		{name: "rejects negative offset", query: "offset=-1", wantError: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("GET", "/?"+test.query, nil)
			limit, offset, err := parseOrganizationLinksPagination(request)
			if (err != nil) != test.wantError {
				t.Fatalf("parseOrganizationLinksPagination() error = %v, wantError %v", err, test.wantError)
			}
			if test.wantError {
				return
			}
			if limit != test.wantLimit || offset != test.wantOffset {
				t.Errorf("parseOrganizationLinksPagination() = (%d, %d), want (%d, %d)", limit, offset, test.wantLimit, test.wantOffset)
			}
		})
	}
}

func TestParseOrganizationLinkFilters(t *testing.T) {
	tests := []struct {
		name       string
		query      string
		wantStatus string
		wantSort   string
		wantError  bool
	}{
		{name: "defaults", wantSort: "recent"},
		{name: "status and click sort", query: "status=expired&sort=clicks_desc", wantStatus: "expired", wantSort: "clicks_desc"},
		{name: "ascending click sort", query: "sort=clicks_asc", wantSort: "clicks_asc"},
		{name: "rejects invalid status", query: "status=pending", wantError: true},
		{name: "rejects invalid sort", query: "sort=unknown", wantError: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("GET", "/?"+test.query, nil)
			status, sortOrder, err := parseOrganizationLinkFilters(request)
			if (err != nil) != test.wantError {
				t.Fatalf("parseOrganizationLinkFilters() error = %v, wantError %v", err, test.wantError)
			}
			if test.wantError {
				return
			}
			if status != test.wantStatus || sortOrder != test.wantSort {
				t.Errorf("parseOrganizationLinkFilters() = (%q, %q), want (%q, %q)",
					status, sortOrder, test.wantStatus, test.wantSort)
			}
		})
	}
}

func TestRequestCountryCode(t *testing.T) {
	tests := []struct {
		name   string
		header string
		want   any
	}{
		{name: "country code", header: "us", want: "US"},
		{name: "unknown country", header: "XX"},
		{name: "tor exit", header: "T1"},
		{name: "invalid country code", header: "USA"},
		{name: "invalid characters", header: "U1"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("GET", "/", nil)
			if test.header != "" {
				request.Header.Set("CF-IPCountry", test.header)
			}
			if got := requestCountryCode(request); got != test.want {
				t.Errorf("requestCountryCode() = %v, want %v", got, test.want)
			}
		})
	}
}
