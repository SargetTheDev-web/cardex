// internal/repository/inventory_report_repository.go

package repository

import (
	"time"

	"gorm.io/gorm"
)

type InventoryCategoryRow struct {
	CategoryID   *int   `gorm:"column:category_id"`
	CategoryName string `gorm:"column:category_name"`
	Count        int64  `gorm:"column:count"`
}

type InventoryBookRow struct {
	BookID          int       `json:"book_id" gorm:"column:book_id"`
	ISBN            *string   `json:"isbn" gorm:"column:isbn"`
	Title           string    `json:"title" gorm:"column:title"`
	Authors         string    `json:"authors" gorm:"column:authors"`
	Edition         *string   `json:"edition" gorm:"column:edition"`
	CategoryName    string    `json:"category_name" gorm:"column:category_name"`
	PublisherName   string    `json:"publisher_name" gorm:"column:publisher_name"`
	PublicationYear *int      `json:"publication_year" gorm:"column:publication_year"`
	Language        *string   `json:"language" gorm:"column:language"`
	TotalCopies     int64     `json:"total_copies" gorm:"column:total_copies"`
	AvailableCopies int64     `json:"available_copies" gorm:"column:available_copies"`
	BorrowedCopies  int64     `json:"borrowed_copies" gorm:"column:borrowed_copies"`
	ReservedCopies  int64     `json:"reserved_copies" gorm:"column:reserved_copies"`
	DamagedCopies   int64     `json:"damaged_copies" gorm:"column:damaged_copies"`
	LostCopies      int64     `json:"lost_copies" gorm:"column:lost_copies"`
	ShelfLocations  *string   `json:"shelf_locations" gorm:"column:shelf_locations"`
	CreatedAt       time.Time `json:"created_at" gorm:"column:created_at"`
	UpdatedAt       time.Time `json:"updated_at" gorm:"column:updated_at"`
}

type InventoryBookCopyRow struct {
	BookID          int       `json:"book_id" gorm:"column:book_id"`
	CopyID          int       `json:"copy_id" gorm:"column:copy_id"`
	Barcode         *string   `json:"barcode" gorm:"column:barcode"`
	ISBN            *string   `json:"isbn" gorm:"column:isbn"`
	Title           string    `json:"title" gorm:"column:title"`
	Authors         string    `json:"authors" gorm:"column:authors"`
	Edition         *string   `json:"edition" gorm:"column:edition"`
	CategoryName    string    `json:"category_name" gorm:"column:category_name"`
	PublisherName   string    `json:"publisher_name" gorm:"column:publisher_name"`
	PublicationYear *int      `json:"publication_year" gorm:"column:publication_year"`
	ShelfLocation   *string   `json:"shelf_location" gorm:"column:shelf_location"`
	CopyStatus      string    `json:"copy_status" gorm:"column:copy_status"`
	CopyAddedAt     time.Time `json:"copy_added_at" gorm:"column:copy_added_at"`
}

type InventoryReportRows struct {
	TitlesRepresented int64
	Borrowed          int64
	Returned          int64
	OnHold            int64
	Overdue           int64

	Categories []InventoryCategoryRow
	Books      []InventoryBookRow
	BookCopies []InventoryBookCopyRow
}

func GetInventoryReport(
	db *gorm.DB,
	fromDate time.Time,
	toDate time.Time,
	categoryID *int,
	roleID *int,
	recordType string,
	publisherID *int,
	searchTerm string,
	copyStatus string,
	shelfLocation string,
) (*InventoryReportRows, error) {

	if db == nil {
		return nil, gorm.ErrInvalidDB
	}

	if recordType != "books" && recordType != "book_copies" {
		return nil, gorm.ErrInvalidData
	}

	result := &InventoryReportRows{
		Categories: make([]InventoryCategoryRow, 0),
		Books:      make([]InventoryBookRow, 0),
		BookCopies: make([]InventoryBookCopyRow, 0),
	}

	// =====================================================
	// 1. CURRENT INVENTORY SUMMARY
	// =====================================================
	// These are current inventory metrics.
	// They are not restricted by fromDate or toDate.
	//
	// TitlesRepresented = all book catalog records.
	// Borrowed          = currently borrowed physical copies.
	// OnHold            = currently reserved physical copies.
	// Overdue           = outstanding loans past their due date.
	//
	// Category filtering applies to all four metrics.

	err := db.Raw(`
		SELECT
			(
				SELECT COUNT(*)
				FROM book b
				WHERE (?::int IS NULL OR b.category_id = ?)
			) AS titles_represented,

			(
				SELECT
					COUNT(DISTINCT bc.copy_id)
				FROM book_copy bc
				JOIN book b ON b.book_id = bc.book_id
				WHERE UPPER(bc.copy_status::text) IN (
					'BORROWED',
					'CHECKED_OUT'
				)
				  AND (?::int IS NULL OR b.category_id = ?)
			)
			+
			(
				SELECT
					COUNT(DISTINCT l.copy_id)
				FROM loan l
				JOIN book_copy bc ON bc.copy_id = l.copy_id
				JOIN book b ON b.book_id = bc.book_id
				WHERE l.return_date IS NULL
				  AND l.due_date < CURRENT_DATE
				  AND UPPER(bc.copy_status::text) NOT IN (
					'BORROWED',
					'CHECKED_OUT'
				  )
				  AND (?::int IS NULL OR b.category_id = ?)
			) AS borrowed,

			(
				SELECT COUNT(*)
				FROM book_copy bc
				JOIN book b ON b.book_id = bc.book_id
				WHERE UPPER(bc.copy_status::text) = 'RESERVED'
				  AND (?::int IS NULL OR b.category_id = ?)
			) AS on_hold,

			(
				SELECT COUNT(DISTINCT l.copy_id)
				FROM loan l
				JOIN book_copy bc ON bc.copy_id = l.copy_id
				JOIN book b ON b.book_id = bc.book_id
				WHERE l.return_date IS NULL
				  AND l.due_date < CURRENT_DATE
				  AND (?::int IS NULL OR b.category_id = ?)
			) AS overdue
	`,
		categoryID, categoryID,
		categoryID, categoryID,
		categoryID, categoryID,
		categoryID, categoryID,
		categoryID, categoryID,
	).Row().Scan(
		&result.TitlesRepresented,
		&result.Borrowed,
		&result.OnHold,
		&result.Overdue,
	)

	if err != nil {
		return nil, err
	}

	// =====================================================
	// 2. RETURNED COPIES DURING REPORTING PERIOD
	// =====================================================
	// Returned is historical, so the date range applies.
	// Role and category filters are also applied here.

	err = db.Raw(`
		SELECT COUNT(*)
		FROM loan l
		JOIN book_copy bc ON bc.copy_id = l.copy_id
		JOIN book b ON b.book_id = bc.book_id
		JOIN "user" u ON u.user_id = l.user_id
		WHERE l.status::text = 'RETURNED'
		  AND l.return_date >= ?::date
		  AND l.return_date < (?::date + INTERVAL '1 day')
		  AND (?::int IS NULL OR b.category_id = ?)
		  AND (?::int IS NULL OR u.role_id = ?)
	`,
		fromDate,
		toDate,
		categoryID,
		categoryID,
		roleID,
		roleID,
	).Row().Scan(&result.Returned)

	if err != nil {
		return nil, err
	}

	// =====================================================
	// 3. HOLDINGS BY CATEGORY
	// =====================================================
	// Includes categories with zero copies.

	err = db.Raw(`
		SELECT
			c.category_id,
			c.category_name,
			COUNT(bc.copy_id) AS count
		FROM category c
		LEFT JOIN book b
			ON b.category_id = c.category_id
		LEFT JOIN book_copy bc
			ON bc.book_id = b.book_id
		WHERE (?::int IS NULL OR c.category_id = ?)
		GROUP BY
			c.category_id,
			c.category_name
		ORDER BY c.category_name
	`,
		categoryID,
		categoryID,
	).Scan(&result.Categories).Error

	if err != nil {
		return nil, err
	}

	// =====================================================
	// 4. BOOK CATALOG TRANSACTIONS
	// =====================================================

	if recordType == "books" {
		err = db.Raw(`
			WITH book_authors AS (
				SELECT
					ba.book_id,
					STRING_AGG(
						a.author_name,
						', '
						ORDER BY a.author_name
					) AS authors
				FROM book_author ba
				JOIN author a
					ON a.author_id = ba.author_id
				GROUP BY ba.book_id
			),

			copy_summary AS (
				SELECT
					bc.book_id,
					COUNT(*) AS total_copies,

					COUNT(*) FILTER (
						WHERE UPPER(bc.copy_status::text) = 'AVAILABLE'
					) AS available_copies,

					COUNT(*) FILTER (
						WHERE UPPER(bc.copy_status::text) IN (
							'BORROWED',
							'CHECKED_OUT'
						)
					) AS borrowed_copies,

					COUNT(*) FILTER (
						WHERE UPPER(bc.copy_status::text) = 'RESERVED'
					) AS reserved_copies,

					COUNT(*) FILTER (
						WHERE UPPER(bc.copy_status::text) = 'DAMAGED'
					) AS damaged_copies,

					COUNT(*) FILTER (
						WHERE UPPER(bc.copy_status::text) = 'LOST'
					) AS lost_copies,

					STRING_AGG(
						DISTINCT bc.shelf_location,
						', '
						ORDER BY bc.shelf_location
					) FILTER (
						WHERE bc.shelf_location IS NOT NULL
						  AND bc.shelf_location <> ''
					) AS shelf_locations

				FROM book_copy bc
				GROUP BY bc.book_id
			)

			SELECT
				b.book_id,
				b.isbn,
				b.title,
				COALESCE(ba.authors, 'Unassigned') AS authors,
				b.edition,
				COALESCE(c.category_name, 'Uncategorized') AS category_name,
				COALESCE(p.publisher_name, 'Unknown Publisher') AS publisher_name,
				b.publication_year,
				b.language,

				COALESCE(cs.total_copies, 0) AS total_copies,
				COALESCE(cs.available_copies, 0) AS available_copies,
				COALESCE(cs.borrowed_copies, 0) AS borrowed_copies,
				COALESCE(cs.reserved_copies, 0) AS reserved_copies,
				COALESCE(cs.damaged_copies, 0) AS damaged_copies,
				COALESCE(cs.lost_copies, 0) AS lost_copies,

				cs.shelf_locations,
				b.created_at,
				b.updated_at

			FROM book b

			LEFT JOIN category c
				ON c.category_id = b.category_id

			LEFT JOIN publisher p
				ON p.publisher_id = b.publisher_id

			LEFT JOIN book_authors ba
				ON ba.book_id = b.book_id

			LEFT JOIN copy_summary cs
				ON cs.book_id = b.book_id

			WHERE (?::int IS NULL OR b.category_id = ?)
			  AND (?::int IS NULL OR b.publisher_id = ?)
			  AND (
					? = ''
					OR b.title ILIKE '%' || ? || '%'
					OR COALESCE(b.isbn, '') ILIKE '%' || ? || '%'
			  )

			ORDER BY
				b.title ASC,
				b.book_id ASC
		`,
			categoryID, categoryID,
			publisherID, publisherID,
			searchTerm, searchTerm, searchTerm,
		).Scan(&result.Books).Error

		if err != nil {
			return nil, err
		}
	}

	// =====================================================
	// 5. INDIVIDUAL PHYSICAL BOOK COPY TRANSACTIONS
	// =====================================================

	if recordType == "book_copies" {
		err = db.Raw(`
			SELECT
				b.book_id,
				bc.copy_id,
				bc.barcode,
				b.isbn,
				b.title,

				COALESCE(
					STRING_AGG(
						DISTINCT a.author_name,
						', '
						ORDER BY a.author_name
					),
					'Unassigned'
				) AS authors,

				b.edition,
				COALESCE(c.category_name, 'Uncategorized') AS category_name,
				COALESCE(p.publisher_name, 'Unknown Publisher') AS publisher_name,
				b.publication_year,
				bc.shelf_location,
				bc.copy_status::text AS copy_status,
				bc.created_at AS copy_added_at

			FROM book_copy bc

			JOIN book b
				ON b.book_id = bc.book_id

			LEFT JOIN category c
				ON c.category_id = b.category_id

			LEFT JOIN publisher p
				ON p.publisher_id = b.publisher_id

			LEFT JOIN book_author ba
				ON ba.book_id = b.book_id

			LEFT JOIN author a
				ON a.author_id = ba.author_id

			WHERE (
					? = ''
					OR UPPER(bc.copy_status::text) = UPPER(?)
			  )
			  AND (
					? = ''
					OR bc.shelf_location ILIKE '%' || ? || '%'
			  )
			  AND (?::int IS NULL OR b.category_id = ?)

			GROUP BY
				b.book_id,
				bc.copy_id,
				bc.barcode,
				b.isbn,
				b.title,
				b.edition,
				c.category_name,
				p.publisher_name,
				b.publication_year,
				bc.shelf_location,
				bc.copy_status,
				bc.created_at

			ORDER BY
				b.title ASC,
				bc.copy_id ASC
		`,
			copyStatus, copyStatus,
			shelfLocation, shelfLocation,
			categoryID, categoryID,
		).Scan(&result.BookCopies).Error

		if err != nil {
			return nil, err
		}
	}

	return result, nil
}
