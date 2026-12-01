package controllers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Harsh7213/shorty/auth"
	"github.com/Harsh7213/shorty/db"
	"github.com/Harsh7213/shorty/handlers"
	"github.com/Harsh7213/shorty/models"
)

const (
	defaultOrganizationLinksPageSize = 50
	maxOrganizationLinksPageSize     = 100
)

// CreateLink creates a short link or returns an existing link with the same destination and expiry.
// @Summary Create a short link
// @Tags Links
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body CreateLinkRequest true "Link destination and organization"
// @Success 201 {object} models.CreateLinkResponse
// @Success 200 {object} models.CreateLinkResponse "An existing matching link was reused"
// @Failure 400 {string} string "Invalid request"
// @Failure 401 {string} string "Authentication required"
// @Failure 403 {string} string "Missing link.manage permission"
// @Failure 409 {string} string "Link with a different expiry already exists"
// @Failure 500 {string} string "Failed to create short link"
// @Router /api/v1/link [post]
func CreateLink(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserID(r)
	if !ok {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}

	var request CreateLinkRequest

	if err := decodeJSON(w, r, &request); err != nil {
		return
	}

	if request.OrganizationID < 1 {
		http.Error(w, "A valid organization_id is required", http.StatusBadRequest)
		return
	}
	if request.LongURL == "" {
		http.Error(w, "Long URL is required", http.StatusBadRequest)
		return
	}
	if !handlers.IsValidURL(request.LongURL) {
		http.Error(w, "Invalid URL format", http.StatusBadRequest)
		return
	}
	if request.ExpiresAt != nil {
		expiry := request.ExpiresAt.UTC()
		request.ExpiresAt = &expiry
	}
	if request.ExpiresAt != nil && !request.ExpiresAt.After(time.Now().UTC()) {
		http.Error(w, "expires_at must be in the future", http.StatusBadRequest)
		return
	}

	tx, err := db.DB.BeginTx(r.Context(), nil)
	if err != nil {
		http.Error(w, "Failed to create short link", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()

	var lockedOrganizationID int64
	err = tx.QueryRowContext(r.Context(), `
		SELECT id
		FROM shorty.organizations
		WHERE id = $1
		FOR UPDATE`, request.OrganizationID).Scan(&lockedOrganizationID)
	if err != nil && err != sql.ErrNoRows {
		http.Error(w, "Failed to verify organization", http.StatusInternalServerError)
		return
	}
	if err == sql.ErrNoRows {
		http.Error(w, "Missing link.manage permission for this organization", http.StatusForbidden)
		return
	}

	var allowed bool
	err = tx.QueryRowContext(r.Context(), `
		SELECT EXISTS (
			SELECT 1
			FROM shorty.organizations
			WHERE id = $1 AND owner_user_id = $2
		) OR EXISTS (
			SELECT 1
			FROM shorty.organization_members
			WHERE organization_id = $1
			  AND user_id = $2
			  AND 'link.manage' = ANY(permissions)
		)`, request.OrganizationID, userID).Scan(&allowed)
	if err != nil {
		http.Error(w, "Failed to verify organization permission", http.StatusInternalServerError)
		return
	}
	if !allowed {
		http.Error(w, "Missing link.manage permission for this organization", http.StatusForbidden)
		return
	}

	var link models.Link
	var reused bool
	var existingExpiryMatches bool
	err = tx.QueryRowContext(r.Context(), `
		SELECT short_url_code, expires_at IS NOT DISTINCT FROM $3
		FROM shorty.links
		WHERE organization_id = $1
		  AND long_url = $2
		  AND status = 'active'
		  AND (expires_at IS NULL OR expires_at > NOW())
		ORDER BY (expires_at IS NOT DISTINCT FROM $3) DESC, created_at DESC
		LIMIT 1`,
		request.OrganizationID, request.LongURL, request.ExpiresAt,
	).Scan(&link.ShortURLCode, &existingExpiryMatches)
	if err == nil {
		if !existingExpiryMatches {
			http.Error(w, "A short link for this destination already exists with a different expiry", http.StatusConflict)
			return
		}
		reused = true
	} else if err != sql.ErrNoRows {
		http.Error(w, "Failed to check for an existing short link", http.StatusInternalServerError)
		return
	}

	if reused {
		if err := tx.Commit(); err != nil {
			http.Error(w, "Failed to create short link", http.StatusInternalServerError)
			return
		}
		link.ShortURL = os.Getenv("DOMAIN") + link.ShortURLCode
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		if err := json.NewEncoder(w).Encode(models.CreateLinkResponse{ShortURL: link.ShortURL, Reused: true}); err != nil {
			log.Printf("failed to write existing short link response: %v", err)
		}
		return
	}

	const maxRetries = 5
	var inserted bool
	for range maxRetries {
		code, err := handlers.GenerateShortURLCode(request.LongURL)
		if err != nil {
			http.Error(w, "Failed to generate short URL code", http.StatusInternalServerError)
			return
		}
		err = tx.QueryRowContext(r.Context(), `
			INSERT INTO shorty.links (
				organization_id, created_by_user_id, created_by_email, created_by_display_name,
				long_url, short_url_code, expires_at
			)
			SELECT $1, $2, u.email, u.display_name, $3, $4, $5
			FROM shorty.users u
			WHERE u.id = $2
			  AND (
				EXISTS (
					SELECT 1 FROM shorty.organizations
					WHERE id = $1 AND owner_user_id = $2
				)
				OR EXISTS (
					SELECT 1
					FROM shorty.organization_members
					WHERE organization_id = $1
					  AND user_id = $2
					  AND 'link.manage' = ANY(permissions)
				)
			  )
			ON CONFLICT (short_url_code) DO NOTHING
			RETURNING id, short_url_code, created_at`,
			request.OrganizationID, userID, request.LongURL, code, request.ExpiresAt,
		).Scan(&link.ID, &link.ShortURLCode, &link.CreatedAt)
		if err == nil {
			inserted = true
			break
		}
		if err != sql.ErrNoRows {
			http.Error(w, "Failed to create short link", http.StatusInternalServerError)
			return
		}
	}
	if !inserted {
		http.Error(w, "Unable to generate a unique short code", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "Failed to create short link", http.StatusInternalServerError)
		return
	}

	link.ShortURL = os.Getenv("DOMAIN") + link.ShortURLCode
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	response := models.CreateLinkResponse{ShortURL: link.ShortURL, Reused: false}
	if err := json.NewEncoder(w).Encode(response); err != nil {
		log.Printf("failed to write created short link response: %v", err)
	}
}

// GetLink redirects to the destination for an active, unexpired short link.
// @Summary Redirect a short link
// @Tags Links
// @Param code path string true "Short link code"
// @Success 302 "Redirect to the destination URL"
// @Failure 400 {string} string "Short code is required"
// @Failure 404 {string} string "Short URL not found"
// @Failure 500 {string} string "Failed to record click event"
// @Router /{code} [get]
func GetLink(w http.ResponseWriter, r *http.Request) {
	code := r.PathValue("code")

	if code == "" {
		http.Error(w, "Short code is required", http.StatusBadRequest)
		return
	}

	var longURL string
	var linkID int64

	err := db.DB.QueryRow(`
		SELECT id, long_url
		FROM shorty.links
		WHERE short_url_code = $1
		AND status = 'active'
		AND (expires_at IS NULL OR expires_at > NOW())`, code).Scan(&linkID, &longURL)

	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "Short URL not found", http.StatusNotFound)
			return
		}

		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}

	countryCode := requestCountryCode(r)
	if _, err = db.DB.Exec(`INSERT INTO shorty.click_events (link_id, country_code) VALUES ($1, $2)`, linkID, countryCode); err != nil {
		http.Error(w, "Failed to record click event", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, longURL, http.StatusFound)
}

// GetLinkStats returns click statistics for a short link.
// @Summary Get short link statistics
// @Description Available to all members of the link's organization; link.manage is only required to change links.
// @Tags Links
// @Produce json
// @Security BearerAuth
// @Param code path string true "Short link code"
// @Success 200 {object} map[string]interface{}
// @Failure 401 {string} string "Authentication required"
// @Failure 403 {string} string "No access to this organization"
// @Failure 404 {string} string "Short URL not found"
// @Failure 500 {string} string "Database error"
// @Router /api/v1/link/stats/{code} [get]
func GetLinkStats(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserID(r)
	if !ok {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}

	code := r.PathValue("code")

	if code == "" {
		http.Error(w, "Short code is required", http.StatusBadRequest)
		return
	}
	organizationID, err := linkOrganizationID(code)
	if err != nil {
		writeLinkLookupError(w, err)
		return
	}
	if !hasOrganizationReadAccess(w, userID, organizationID) {
		return
	}

	var link models.Link
	var totalClicks int64

	err = db.DB.QueryRow(`
        SELECT l.id, l.long_url, l.short_url_code, l.created_at, COUNT(c.id) AS total_clicks
        FROM shorty.links l
        LEFT JOIN shorty.click_events c ON l.id = c.link_id
        WHERE l.short_url_code = $1
        GROUP BY l.id`, code).Scan(
		&link.ID,
		&link.LongURL,
		&link.ShortURLCode,
		&link.CreatedAt,
		&totalClicks,
	)

	if err != nil {
		if err == sql.ErrNoRows {
			http.Error(w, "Short URL not found", http.StatusNotFound)
			return
		}
		http.Error(w, "Database error", http.StatusInternalServerError)
		return
	}
	link.ShortURL = os.Getenv("DOMAIN") + link.ShortURLCode

	response := map[string]any{
		"link":         link,
		"total_clicks": totalClicks,
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(response)
}

// ListOrganizationLinks returns links and click summaries for an organization.
// @Summary List organization links
// @Description Available to all organization members. The link.manage permission is required only to create or change links.
// @Tags Links
// @Produce json
// @Security BearerAuth
// @Param organizationID path int true "Organization ID"
// @Param limit query int false "Maximum links to return (max 100)"
// @Param offset query int false "Number of matching links to skip"
// @Param search query string false "Filter by short or destination URL"
// @Param status query string false "Filter by status" Enums(active,disabled,revoked,expired)
// @Param sort query string false "Sort order" Enums(recent,clicks_desc,clicks_asc) default(recent)
// @Success 200 {object} OrganizationLinksPage
// @Failure 400 {string} string "Invalid organization ID, pagination parameters, status, or sort order"
// @Failure 401 {string} string "Authentication required"
// @Failure 403 {string} string "No access to this organization"
// @Failure 500 {string} string "Failed to list organization links"
// @Router /api/v1/org/{organizationID}/links [get]
func ListOrganizationLinks(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserID(r)
	if !ok {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}
	organizationID, err := strconv.ParseInt(r.PathValue("organizationID"), 10, 64)
	if err != nil || organizationID < 1 {
		http.Error(w, "A valid organizationID is required", http.StatusBadRequest)
		return
	}
	if !hasOrganizationReadAccess(w, userID, organizationID) {
		return
	}

	limit, offset, err := parseOrganizationLinksPagination(r)
	if err != nil {
		http.Error(w, "Invalid pagination parameters", http.StatusBadRequest)
		return
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))
	statusFilter, sortOrder, err := parseOrganizationLinkFilters(r)
	if err != nil {
		http.Error(w, "Invalid status or sort filter", http.StatusBadRequest)
		return
	}

	page := OrganizationLinksPage{Links: make([]OrganizationLink, 0)}
	if err := db.DB.QueryRowContext(r.Context(),
		`SELECT COUNT(*) FROM shorty.links WHERE organization_id = $1`,
		organizationID,
	).Scan(&page.OrganizationCount); err != nil {
		http.Error(w, "Failed to count organization links", http.StatusInternalServerError)
		return
	}

	filteredLinksCTE := `
		WITH filtered_links AS (
			SELECT l.id, l.long_url, l.short_url_code, l.status, l.expires_at,
				l.created_at, l.created_by_user_id, l.created_by_email,
				l.created_by_display_name, COUNT(*) OVER() AS total_count
			FROM shorty.links l
			WHERE l.organization_id = $1
			  AND (
				$6 = ''
				OR ($6 = 'active' AND l.status = 'active'
					AND (l.expires_at IS NULL OR l.expires_at > NOW()))
				OR ($6 = 'disabled' AND l.status = 'disabled')
				OR ($6 = 'revoked' AND l.status = 'revoked')
				OR ($6 = 'expired' AND l.status = 'active'
					AND l.expires_at <= NOW())
			  )
			  AND (
				$4 = ''
				OR STRPOS(LOWER(l.long_url), LOWER($4)) > 0
				OR STRPOS(LOWER(l.short_url_code), LOWER($4)) > 0
				OR STRPOS(LOWER($5 || l.short_url_code), LOWER($4)) > 0
			  )
		),
	`
	var linksQuery string
	if sortOrder == "clicks_desc" || sortOrder == "clicks_asc" {
		sortDirection := "DESC"
		if sortOrder == "clicks_asc" {
			sortDirection = "ASC"
		}
		linksQuery = filteredLinksCTE + `
		click_counts AS (
			SELECT c.link_id, COUNT(*) AS total_clicks
			FROM shorty.click_events c
			JOIN filtered_links f ON f.id = c.link_id
			GROUP BY c.link_id
		),
		paged_links AS (
			SELECT f.*, COALESCE(cc.total_clicks, 0) AS total_clicks
			FROM filtered_links f
			LEFT JOIN click_counts cc ON cc.link_id = f.id
			ORDER BY COALESCE(cc.total_clicks, 0) ` + sortDirection + `, f.created_at DESC, f.id DESC
			LIMIT $2 OFFSET $3
		),
		link_countries AS (
			SELECT c.link_id,
				string_agg(DISTINCT c.country_code, ',' ORDER BY c.country_code)
					FILTER (WHERE c.country_code IS NOT NULL) AS country_codes
			FROM shorty.click_events c
			JOIN paged_links p ON p.id = c.link_id
			GROUP BY c.link_id
		)
		SELECT p.id, p.long_url, p.short_url_code, p.status, p.expires_at,
			p.created_at, p.created_by_user_id, p.created_by_email,
			p.created_by_display_name, p.total_count, p.total_clicks,
			c.country_codes
		FROM paged_links p
		LEFT JOIN link_countries c ON c.link_id = p.id
		ORDER BY p.total_clicks ` + sortDirection + `, p.created_at DESC, p.id DESC`
	} else {
		linksQuery = filteredLinksCTE + `
		paged_links AS (
			SELECT *
			FROM filtered_links
			ORDER BY created_at DESC, id DESC
			LIMIT $2 OFFSET $3
		),
		link_stats AS (
			SELECT c.link_id, COUNT(*) AS total_clicks,
				string_agg(DISTINCT c.country_code, ',' ORDER BY c.country_code)
					FILTER (WHERE c.country_code IS NOT NULL) AS country_codes
			FROM shorty.click_events c
			JOIN paged_links p ON p.id = c.link_id
			GROUP BY c.link_id
		)
		SELECT p.id, p.long_url, p.short_url_code, p.status, p.expires_at,
			p.created_at, p.created_by_user_id, p.created_by_email,
			p.created_by_display_name, p.total_count,
			COALESCE(s.total_clicks, 0), s.country_codes
		FROM paged_links p
		LEFT JOIN link_stats s ON s.link_id = p.id
		ORDER BY p.created_at DESC, p.id DESC`
	}

	rows, err := db.DB.QueryContext(r.Context(), linksQuery,
		organizationID, limit+1, offset, search, os.Getenv("DOMAIN"), statusFilter)
	if err != nil {
		http.Error(w, "Failed to list organization links", http.StatusInternalServerError)
		return
	}
	defer rows.Close()

	for rows.Next() {
		var link OrganizationLink
		var expiresAt sql.NullTime
		var createdByUserID sql.NullInt64
		var countryCodes sql.NullString
		var totalCount int64
		if err := rows.Scan(
			&link.ID, &link.LongURL, &link.ShortURLCode, &link.Status,
			&expiresAt, &link.CreatedAt, &createdByUserID,
			&link.CreatedBy.Email, &link.CreatedBy.DisplayName, &totalCount,
			&link.TotalClicks, &countryCodes,
		); err != nil {
			http.Error(w, "Failed to read organization links", http.StatusInternalServerError)
			return
		}
		page.TotalCount = totalCount
		link.CountryCodes = make([]string, 0)
		if countryCodes.Valid {
			link.CountryCodes = strings.Split(countryCodes.String, ",")
		}
		if createdByUserID.Valid {
			link.CreatedBy.UserID = &createdByUserID.Int64
		}
		if expiresAt.Valid {
			expiry := expiresAt.Time.UTC()
			link.ExpiresAt = &expiry
		}
		link.ShortURL = os.Getenv("DOMAIN") + link.ShortURLCode
		page.Links = append(page.Links, link)
	}
	if err := rows.Err(); err != nil {
		http.Error(w, "Failed to read organization links", http.StatusInternalServerError)
		return
	}
	if len(page.Links) > limit {
		page.HasMore = true
		page.Links = page.Links[:limit]
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(page); err != nil {
		log.Printf("failed to write organization links response: %v", err)
	}
}

func parseOrganizationLinksPagination(r *http.Request) (int, int64, error) {
	limit := defaultOrganizationLinksPageSize
	if value := r.URL.Query().Get("limit"); value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil {
			return 0, 0, err
		}
		if parsed < 1 {
			return 0, 0, errors.New("limit must be positive")
		}
		if parsed < maxOrganizationLinksPageSize {
			limit = parsed
		} else {
			limit = maxOrganizationLinksPageSize
		}
	}

	var offset int64
	if value := r.URL.Query().Get("offset"); value != "" {
		parsed, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return 0, 0, err
		}
		if parsed < 0 {
			return 0, 0, errors.New("offset cannot be negative")
		}
		offset = parsed
	}
	return limit, offset, nil
}

func parseOrganizationLinkFilters(r *http.Request) (string, string, error) {
	status := r.URL.Query().Get("status")
	switch status {
	case "", "active", "disabled", "revoked", "expired":
	default:
		return "", "", errors.New("invalid status filter")
	}

	sortOrder := r.URL.Query().Get("sort")
	switch sortOrder {
	case "", "recent":
		sortOrder = "recent"
	case "clicks_desc", "clicks_asc":
	default:
		return "", "", errors.New("invalid sort order")
	}
	return status, sortOrder, nil
}

// GetOrganizationSummary returns all-workspace link and click totals.
// @Summary Get organization summary
// @Tags Links
// @Produce json
// @Security BearerAuth
// @Param organizationID path int true "Organization ID"
// @Success 200 {object} OrganizationSummary
// @Failure 400 {string} string "Invalid organization ID"
// @Failure 401 {string} string "Authentication required"
// @Failure 403 {string} string "No access to this organization"
// @Failure 500 {string} string "Failed to load organization summary"
// @Router /api/v1/org/{organizationID}/summary [get]
func GetOrganizationSummary(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserID(r)
	if !ok {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}
	organizationID, err := strconv.ParseInt(r.PathValue("organizationID"), 10, 64)
	if err != nil || organizationID < 1 {
		http.Error(w, "A valid organizationID is required", http.StatusBadRequest)
		return
	}
	if !hasOrganizationReadAccess(w, userID, organizationID) {
		return
	}

	summary, err := loadOrganizationSummary(r.Context(), organizationID)
	if err != nil {
		http.Error(w, "Failed to load organization summary", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(summary); err != nil {
		log.Printf("failed to write organization summary response: %v", err)
	}
}

func loadOrganizationSummary(ctx context.Context, organizationID int64) (OrganizationSummary, error) {
	rows, err := db.DB.QueryContext(ctx, `
		WITH link_clicks AS MATERIALIZED (
			SELECT l.id, l.short_url_code, l.status, l.expires_at, COUNT(c.id) AS total_clicks
			FROM shorty.links l
			LEFT JOIN shorty.click_events c ON c.link_id = l.id
			WHERE l.organization_id = $1
			GROUP BY l.id
		),
		summary AS (
			SELECT COUNT(*) AS total_links,
				COALESCE(SUM(total_clicks), 0) AS total_clicks,
				COUNT(*) FILTER (
					WHERE status = 'active'
					  AND (expires_at IS NULL OR expires_at > NOW())
				) AS active_links
			FROM link_clicks
		),
		top_links AS (
			SELECT id, short_url_code, total_clicks
			FROM link_clicks
			ORDER BY total_clicks DESC, id DESC
			LIMIT 4
		)
		SELECT summary.total_links, summary.total_clicks, summary.active_links,
			top_links.id, top_links.short_url_code, top_links.total_clicks
		FROM summary
		LEFT JOIN top_links ON TRUE
		ORDER BY top_links.total_clicks DESC NULLS LAST, top_links.id DESC`,
		organizationID)
	if err != nil {
		return OrganizationSummary{}, err
	}
	defer rows.Close()

	summary := OrganizationSummary{TopLinks: make([]OrganizationSummaryLink, 0, 4)}
	for rows.Next() {
		var id sql.NullInt64
		var code sql.NullString
		var clicks sql.NullInt64
		if err := rows.Scan(
			&summary.TotalLinks, &summary.TotalClicks, &summary.ActiveLinks,
			&id, &code, &clicks,
		); err != nil {
			return OrganizationSummary{}, err
		}
		if !id.Valid {
			continue
		}
		if !code.Valid || !clicks.Valid {
			return OrganizationSummary{}, errors.New("incomplete top link summary")
		}
		summary.TopLinks = append(summary.TopLinks, OrganizationSummaryLink{
			ID:          id.Int64,
			ShortURL:    os.Getenv("DOMAIN") + code.String,
			TotalClicks: clicks.Int64,
		})
	}
	if err := rows.Err(); err != nil {
		return OrganizationSummary{}, err
	}
	return summary, nil
}

// GetLinkAnalytics returns daily and country click totals for an organization.
// @Summary Get link analytics
// @Description Available to all organization members, including members without link.manage.
// @Description By default, returns country totals without daily link series.
// @Description When link_id is specified, returns daily analytics only for that link.
// @Tags Links
// @Produce json
// @Security BearerAuth
// @Param organizationID path int true "Organization ID"
// @Param period query string false "Reporting window" Enums(week,month) default(week)
// @Param link_id query int false "Include daily analytics for this link only"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {string} string "Invalid organization ID, period, or link_id"
// @Failure 401 {string} string "Authentication required"
// @Failure 403 {string} string "No access to this organization"
// @Failure 500 {string} string "Failed to load analytics"
// @Router /api/v1/org/{organizationID}/analytics [get]
func GetLinkAnalytics(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserID(r)
	if !ok {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}
	organizationID, err := strconv.ParseInt(r.PathValue("organizationID"), 10, 64)
	if err != nil || organizationID < 1 {
		http.Error(w, "A valid organizationID is required", http.StatusBadRequest)
		return
	}
	if !hasOrganizationReadAccess(w, userID, organizationID) {
		return
	}

	period := r.URL.Query().Get("period")
	days := 7
	switch period {
	case "", "week":
		period = "week"
	case "month":
		days = 30
	default:
		http.Error(w, "period must be week or month", http.StatusBadRequest)
		return
	}

	var linkID int64
	if rawLinkID := r.URL.Query().Get("link_id"); rawLinkID != "" {
		linkID, err = strconv.ParseInt(rawLinkID, 10, 64)
		if err != nil || linkID < 1 {
			http.Error(w, "A valid link_id is required", http.StatusBadRequest)
			return
		}
	}

	type dailyClicks struct {
		Date   string `json:"date"`
		Clicks int64  `json:"clicks"`
	}
	type linkAnalytics struct {
		LinkID int64         `json:"link_id"`
		Clicks []dailyClicks `json:"clicks"`
	}
	type countryClicks struct {
		CountryCode string `json:"country_code"`
		Clicks      int64  `json:"clicks"`
	}
	links := make([]linkAnalytics, 0)
	if linkID != 0 {
		rows, err := db.DB.QueryContext(r.Context(), `
			SELECT l.id, TO_CHAR(calendar.day, 'YYYY-MM-DD'), COUNT(c.id)
			FROM shorty.links l
			CROSS JOIN GENERATE_SERIES(
				CURRENT_DATE - ($2::int - 1),
				CURRENT_DATE,
				INTERVAL '1 day'
			) AS calendar(day)
			LEFT JOIN shorty.click_events c
				ON c.link_id = l.id
				AND c.clicked_at >= calendar.day
				AND c.clicked_at < calendar.day + INTERVAL '1 day'
			WHERE l.organization_id = $1
			  AND l.id = $3
			GROUP BY l.id, l.created_at, calendar.day
			ORDER BY l.created_at DESC, l.id, calendar.day`,
			organizationID, days, linkID)
		if err != nil {
			http.Error(w, "Failed to load link analytics", http.StatusInternalServerError)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var resultLinkID int64
			var day dailyClicks
			if err := rows.Scan(&resultLinkID, &day.Date, &day.Clicks); err != nil {
				http.Error(w, "Failed to read link analytics", http.StatusInternalServerError)
				return
			}
			if len(links) == 0 || links[len(links)-1].LinkID != resultLinkID {
				links = append(links, linkAnalytics{
					LinkID: resultLinkID,
					Clicks: make([]dailyClicks, 0, days),
				})
			}
			links[len(links)-1].Clicks = append(links[len(links)-1].Clicks, day)
		}
		if err := rows.Err(); err != nil {
			http.Error(w, "Failed to read link analytics", http.StatusInternalServerError)
			return
		}
	}

	countries := make([]countryClicks, 0)
	if linkID == 0 {
		countryRows, err := db.DB.QueryContext(r.Context(), `
			SELECT COALESCE(c.country_code, ''), COUNT(*)
			FROM shorty.click_events c
			JOIN shorty.links l ON l.id = c.link_id
			WHERE l.organization_id = $1
			GROUP BY c.country_code
			ORDER BY COUNT(*) DESC, c.country_code ASC NULLS LAST`, organizationID)
		if err != nil {
			http.Error(w, "Failed to load country analytics", http.StatusInternalServerError)
			return
		}
		defer countryRows.Close()
		for countryRows.Next() {
			var country countryClicks
			if err := countryRows.Scan(&country.CountryCode, &country.Clicks); err != nil {
				http.Error(w, "Failed to read country analytics", http.StatusInternalServerError)
				return
			}
			countries = append(countries, country)
		}
		if err := countryRows.Err(); err != nil {
			http.Error(w, "Failed to read country analytics", http.StatusInternalServerError)
			return
		}
	}

	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(map[string]any{
		"period":    period,
		"links":     links,
		"countries": countries,
	}); err != nil {
		log.Printf("failed to write organization analytics response: %v", err)
	}
}

// DeleteLink revokes a short link.
// @Summary Revoke a short link
// @Tags Links
// @Produce json
// @Security BearerAuth
// @Param code path string true "Short link code"
// @Success 200 {object} map[string]string
// @Failure 401 {string} string "Authentication required"
// @Failure 403 {string} string "Missing link.manage permission"
// @Failure 404 {string} string "Short URL not found"
// @Failure 500 {string} string "Failed to revoke link"
// @Router /api/v1/link/{code} [delete]
func DeleteLink(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserID(r)
	if !ok {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}

	code := r.PathValue("code")

	if code == "" {
		http.Error(w, "Short code is required", http.StatusBadRequest)
		return
	}

	organizationID, err := linkOrganizationID(code)
	if err != nil {
		writeLinkLookupError(w, err)
		return
	}
	if !hasLinkPermission(w, userID, organizationID) {
		return
	}

	result, err := db.DB.Exec(`
		UPDATE shorty.links
		SET status = 'revoked',
		    revoked_at = COALESCE(revoked_at, NOW()),
		    updated_at = NOW()
		WHERE short_url_code = $1
		AND organization_id = $2
		AND (
		    EXISTS (
		        SELECT 1 FROM shorty.organizations
		        WHERE id = $2 AND owner_user_id = $3
		    )
		    OR EXISTS (
		        SELECT 1
		        FROM shorty.organization_members
		        WHERE organization_id = $2
		          AND user_id = $3
		          AND 'link.manage' = ANY(permissions)
		    )
		)`, code, organizationID, userID)
	if err != nil {
		http.Error(w, "Failed to revoke link", http.StatusInternalServerError)
		return
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		http.Error(w, "Failed to verify revocation", http.StatusInternalServerError)
		return
	}
	if rowsAffected == 0 {
		if !hasLinkPermission(w, userID, organizationID) {
			return
		}
		http.Error(w, "Short URL not found", http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{
		"message": "Short URL revoked successfully",
	})
}

// UpdateLink changes a short link's status and/or expiration.
// @Summary Update a short link
// @Tags Links
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param code path string true "Short link code"
// @Param body body UpdateLinkRequest true "Fields to update; use null to clear expires_at"
// @Success 200 {object} map[string]interface{}
// @Failure 400 {string} string "Invalid request"
// @Failure 401 {string} string "Authentication required"
// @Failure 403 {string} string "Missing link.manage permission"
// @Failure 404 {string} string "Short URL not found"
// @Failure 409 {string} string "Expired links cannot be disabled or revoked links cannot be changed"
// @Failure 500 {string} string "Failed to update link"
// @Router /api/v1/link/{code} [patch]
func UpdateLink(w http.ResponseWriter, r *http.Request) {
	userID, ok := auth.UserID(r)
	if !ok {
		http.Error(w, "Authentication required", http.StatusUnauthorized)
		return
	}

	code := r.PathValue("code")
	if code == "" {
		http.Error(w, "Short code is required", http.StatusBadRequest)
		return
	}

	var request UpdateLinkRequest
	if err := decodeJSON(w, r, &request); err != nil {
		return
	}
	if request.Status == nil && len(request.ExpiresAt) == 0 {
		http.Error(w, "At least one of status or expires_at is required", http.StatusBadRequest)
		return
	}

	if request.Status != nil {
		*request.Status = strings.ToLower(*request.Status)
		if *request.Status != "active" && *request.Status != "disabled" && *request.Status != "revoked" {
			http.Error(w, "status must be active, disabled, or revoked", http.StatusBadRequest)
			return
		}
	}

	var expiresAt *time.Time
	expiryProvided := len(request.ExpiresAt) > 0
	if expiryProvided && string(request.ExpiresAt) != "null" {
		var parsed time.Time
		if err := json.Unmarshal(request.ExpiresAt, &parsed); err != nil {
			http.Error(w, "expires_at must be a timestamp or null", http.StatusBadRequest)
			return
		}
		parsed = parsed.UTC()
		if !parsed.After(time.Now().UTC()) {
			http.Error(w, "expires_at must be in the future", http.StatusBadRequest)
			return
		}
		expiresAt = &parsed
	}

	organizationID, err := linkOrganizationID(code)
	if err != nil {
		writeLinkLookupError(w, err)
		return
	}
	if !hasLinkPermission(w, userID, organizationID) {
		return
	}

	var status any
	if request.Status != nil {
		status = *request.Status
	}
	var updatedStatus string
	var updatedExpiry *time.Time
	err = db.DB.QueryRow(`
		UPDATE shorty.links
		SET status = COALESCE($1, status),
		    revoked_at = CASE
		        WHEN $1 = 'revoked' THEN COALESCE(revoked_at, NOW())
		        WHEN $1 IN ('active', 'disabled') THEN NULL
		        ELSE revoked_at
		    END,
		    expires_at = CASE WHEN $2 THEN $3 ELSE expires_at END,
		    updated_at = NOW()
		WHERE short_url_code = $4
		AND organization_id = $5
		AND status <> 'revoked'
		AND ($1 IS DISTINCT FROM 'disabled' OR expires_at IS NULL OR expires_at > NOW())
		AND (
		    EXISTS (
		        SELECT 1 FROM shorty.organizations
		        WHERE id = $5 AND owner_user_id = $6
		    )
		    OR EXISTS (
		        SELECT 1
		        FROM shorty.organization_members
		        WHERE organization_id = $5
		          AND user_id = $6
		          AND 'link.manage' = ANY(permissions)
		    )
		)
		RETURNING status, expires_at`,
		status, expiryProvided, expiresAt, code, organizationID, userID,
	).Scan(&updatedStatus, &updatedExpiry)
	if err != nil {
		if err == sql.ErrNoRows {
			if !hasLinkPermission(w, userID, organizationID) {
				return
			}
			if request.Status != nil && *request.Status == "disabled" {
				var expired bool
				checkErr := db.DB.QueryRow(`
					SELECT status <> 'revoked' AND expires_at IS NOT NULL AND expires_at <= NOW()
					FROM shorty.links
					WHERE short_url_code = $1 AND organization_id = $2`, code, organizationID).Scan(&expired)
				if checkErr != nil && checkErr != sql.ErrNoRows {
					http.Error(w, "Failed to verify link expiration", http.StatusInternalServerError)
					return
				}
				if checkErr == nil && expired {
					http.Error(w, "Expired links cannot be disabled", http.StatusConflict)
					return
				}
			}
			http.Error(w, "Revoked links cannot be changed", http.StatusConflict)
			return
		}
		http.Error(w, "Failed to update link", http.StatusInternalServerError)
		return
	}
	if updatedExpiry != nil {
		expiry := updatedExpiry.UTC()
		updatedExpiry = &expiry
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{
		"status":     updatedStatus,
		"expires_at": updatedExpiry,
	})
}

func requestCountryCode(r *http.Request) any {
	countryCode := strings.ToUpper(strings.TrimSpace(r.Header.Get("CF-IPCountry")))
	if len(countryCode) != 2 || countryCode == "XX" || countryCode == "T1" {
		return nil
	}
	for _, char := range countryCode {
		if char < 'A' || char > 'Z' {
			return nil
		}
	}
	return countryCode
}

func hasOrganizationReadAccess(w http.ResponseWriter, userID, organizationID int64) bool {
	var allowed bool
	err := db.DB.QueryRow(`
		SELECT EXISTS (
			SELECT 1
			FROM shorty.organizations
			WHERE id = $1 AND owner_user_id = $2
		) OR EXISTS (
			SELECT 1
			FROM shorty.organization_members
			WHERE organization_id = $1
			  AND user_id = $2
		)`, organizationID, userID).Scan(&allowed)
	if err != nil {
		http.Error(w, "Failed to verify organization access", http.StatusInternalServerError)
		return false
	}
	if !allowed {
		http.Error(w, "No access to this organization", http.StatusForbidden)
		return false
	}
	return true
}

func hasLinkPermission(w http.ResponseWriter, userID, organizationID int64) bool {
	var allowed bool
	err := db.DB.QueryRow(`
		SELECT EXISTS (
			SELECT 1
			FROM shorty.organizations
			WHERE id = $1 AND owner_user_id = $2
		) OR EXISTS (
			SELECT 1
			FROM shorty.organization_members
			WHERE organization_id = $1
			  AND user_id = $2
			  AND 'link.manage' = ANY(permissions)
		)`, organizationID, userID).Scan(&allowed)
	if err != nil {
		http.Error(w, "Failed to verify organization permission", http.StatusInternalServerError)
		return false
	}
	if !allowed {
		http.Error(w, "Missing link.manage permission for this organization", http.StatusForbidden)
		return false
	}
	return true
}

func linkOrganizationID(code string) (int64, error) {
	var organizationID int64
	err := db.DB.QueryRow(
		`SELECT organization_id FROM shorty.links WHERE short_url_code = $1`,
		code,
	).Scan(&organizationID)
	return organizationID, err
}

func writeLinkLookupError(w http.ResponseWriter, err error) {
	if err == sql.ErrNoRows {
		http.Error(w, "Short URL not found", http.StatusNotFound)
		return
	}
	http.Error(w, "Database error", http.StatusInternalServerError)
}
