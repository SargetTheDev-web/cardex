// internal/handler/inventory_report_handler.go

package handler

import (
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"backend/internal/repository"
)

type InventoryReportResponse struct {
	Status             int                         `json:"status"`
	Meta               InventoryReportMeta         `json:"meta"`
	Summary            InventoryReportSummary      `json:"summary"`
	HoldingsByCategory InventoryHoldingsByCategory `json:"holdings_by_category"`
	Transactions       []any                       `json:"transactions"`
}

type InventoryReportMeta struct {
	ReportType  string                 `json:"report_type"`
	ReportTitle string                 `json:"report_title"`
	Status      string                 `json:"status"`
	Filters     InventoryReportFilters `json:"filters"`
}

type InventoryReportFilters struct {
	DateRangeLabel string `json:"date_range_label"`
	FromDate       string `json:"from_date"`
	ToDate         string `json:"to_date"`
	Category       string `json:"category"`
	Role           string `json:"role"`
	RecordType     string `json:"record_type"`
	Publisher      string `json:"publisher"`
	SearchTerm     string `json:"search_term"`
	CopyStatus     string `json:"copy_status"`
	ShelfLocation  string `json:"shelf_location"`
}

type InventoryReportSummary struct {
	TitlesRepresented int64 `json:"titles_represented"`
	Borrowed          int64 `json:"borrowed"`
	Returned          int64 `json:"returned"`
	OnHold            int64 `json:"on_hold"`
}

type InventoryHoldingsByCategory struct {
	TotalRecords int64                   `json:"total_records"`
	Items        []InventoryCategoryItem `json:"items"`
}

type InventoryCategoryItem struct {
	Name       string  `json:"name"`
	Percentage float64 `json:"percentage"`
	Count      int64   `json:"count"`
}

func GetInventoryReportHandler(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {

		// Date range
		fromDate, err := time.Parse("2006-01-02", c.Query("from_date"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "from_date must use YYYY-MM-DD format",
			})
			return
		}

		toDate, err := time.Parse("2006-01-02", c.Query("to_date"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "to_date must use YYYY-MM-DD format",
			})
			return
		}

		if toDate.Before(fromDate) {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "to_date must be on or after from_date",
			})
			return
		}

		// Dataset selector. Defaults to books for backward compatibility.
		recordType := strings.ToLower(strings.TrimSpace(c.DefaultQuery(
			"record_type",
			"books",
		)))

		if recordType != "books" && recordType != "book_copies" {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "record_type must be either 'books' or 'book_copies'",
			})
			return
		}

		// Shared category filter
		categoryID, err := parseOptionalPositiveInt(c.Query("category_id"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "category_id must be a positive integer",
			})
			return
		}

		// Existing summary filter
		roleID, err := parseOptionalPositiveInt(c.Query("role_id"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "role_id must be a positive integer",
			})
			return
		}

		// Books-only filter
		publisherID, err := parseOptionalPositiveInt(c.Query("publisher_id"))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "publisher_id must be a positive integer",
			})
			return
		}

		searchTerm := strings.TrimSpace(c.Query("search_term"))
		if len(searchTerm) > 100 {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "search_term must not exceed 100 characters",
			})
			return
		}

		// Book-copy-only filters
		copyStatus := strings.TrimSpace(c.Query("copy_status"))
		if len(copyStatus) > 30 {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "copy_status must not exceed 30 characters",
			})
			return
		}

		shelfLocation := strings.TrimSpace(c.Query("shelf_location"))
		if len(shelfLocation) > 100 {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "shelf_location must not exceed 100 characters",
			})
			return
		}

		// Avoid silently ignoring filters that do not apply to the selected dataset.
		if recordType == "books" && (copyStatus != "" || shelfLocation != "") {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "copy_status and shelf_location require record_type=book_copies",
			})
			return
		}

		if recordType == "book_copies" && (publisherID != nil || searchTerm != "") {
			c.JSON(http.StatusBadRequest, gin.H{
				"status": 400,
				"error":  "publisher_id and search_term require record_type=books",
			})
			return
		}

		rows, err := repository.GetInventoryReport(
			db,
			fromDate,
			toDate,
			categoryID,
			roleID,
			recordType,
			publisherID,
			searchTerm,
			copyStatus,
			shelfLocation,
		)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{
				"status": 500,
				"error":  "failed to retrieve inventory report",
			})
			return
		}

		// Holdings by category
		categories := make([]InventoryCategoryItem, 0, len(rows.Categories))
		var totalCopies int64

		for _, row := range rows.Categories {
			totalCopies += row.Count
		}

		for _, row := range rows.Categories {
			percentage := 0.0

			if totalCopies > 0 {
				percentage = float64(row.Count) / float64(totalCopies) * 100
			}

			categories = append(categories, InventoryCategoryItem{
				Name:       row.CategoryName,
				Percentage: percentage,
				Count:      row.Count,
			})
		}

		sort.Slice(categories, func(i, j int) bool {
			return categories[i].Name < categories[j].Name
		})

		// Filter labels
		categoryLabel := "All categories"
		if categoryID != nil {
			categoryLabel = "Category ID: " + strconv.Itoa(*categoryID)
		}

		roleLabel := "All users"
		if roleID != nil {
			roleLabel = "Role ID: " + strconv.Itoa(*roleID)
		}

		publisherLabel := "All publishers"
		if publisherID != nil {
			publisherLabel = "Publisher ID: " + strconv.Itoa(*publisherID)
		}

		// Populate the selected dataset.
		transactions := make([]any, 0)

		if recordType == "books" {
			for _, book := range rows.Books {
				transactions = append(transactions, book)
			}
		} else {
			for _, copy := range rows.BookCopies {
				transactions = append(transactions, copy)
			}
		}

		response := InventoryReportResponse{
			Status: 200,
			Meta: InventoryReportMeta{
				ReportType:  "inventory_report",
				ReportTitle: "Inventory report",
				Status:      "ready",
				Filters: InventoryReportFilters{
					DateRangeLabel: "Custom range",
					FromDate:       fromDate.Format("2006-01-02"),
					ToDate:         toDate.Format("2006-01-02"),
					Category:       categoryLabel,
					Role:           roleLabel,
					RecordType:     recordType,
					Publisher:      publisherLabel,
					SearchTerm:     searchTerm,
					CopyStatus:     copyStatus,
					ShelfLocation:  shelfLocation,
				},
			},
			Summary: InventoryReportSummary{
				TitlesRepresented: rows.TitlesRepresented,
				Borrowed:          rows.Borrowed,
				Returned:          rows.Returned,
				OnHold:            rows.OnHold,
			},
			HoldingsByCategory: InventoryHoldingsByCategory{
				TotalRecords: totalCopies,
				Items:        categories,
			},
			Transactions: transactions,
		}

		c.JSON(http.StatusOK, response)
	}
}

func parseOptionalPositiveInt(value string) (*int, error) {
	if value == "" {
		return nil, nil
	}

	parsed, err := strconv.Atoi(value)
	if err != nil || parsed <= 0 {
		return nil, strconv.ErrSyntax
	}

	return &parsed, nil
}
