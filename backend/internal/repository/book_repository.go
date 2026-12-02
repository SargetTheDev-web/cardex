// internal/repository/book_repository.go

package repository

import (
	"errors"
	"strings"
	"time"

	model "backend/internal/models"

	"gorm.io/gorm"
)

// CreateBook inserts a book record.
func CreateBook(db *gorm.DB, book *model.Book) error {
	return db.Create(book).Error
}

// GetAllBooks retrieves books with their categories, publishers,
// authors, author IDs, and physical copy availability summaries.
func GetAllBooks(db *gorm.DB) ([]model.Book, error) {
	if db == nil {
		return nil, gorm.ErrInvalidData
	}

	var books []model.Book

	// Query 1: Retrieve all books.
	if err := db.Order("book_id ASC").Find(&books).Error; err != nil {
		return nil, err
	}

	if len(books) == 0 {
		return []model.Book{}, nil
	}

	// Collect book IDs.
	bookIDs := make([]int, 0, len(books))

	for _, book := range books {
		bookIDs = append(bookIDs, book.BookID)
	}

	// --------------------------------------------------
	// Query 2: Retrieve categories.
	// --------------------------------------------------

	var categories []model.Category

	if err := db.Where(
		"category_id IN ?",
		func() []int {
			ids := make([]int, 0, len(books))

			for _, book := range books {
				if book.CategoryID != nil {
					ids = append(ids, *book.CategoryID)
				}
			}

			return ids
		}(),
	).Find(&categories).Error; err != nil {
		return nil, err
	}

	categoryMap := make(map[int]model.Category, len(categories))

	for _, category := range categories {
		categoryMap[category.CategoryID] = category
	}

	// --------------------------------------------------
	// Query 3: Retrieve publishers.
	// --------------------------------------------------

	var publishers []model.Publisher

	if err := db.Where(
		"publisher_id IN ?",
		func() []int {
			ids := make([]int, 0, len(books))

			for _, book := range books {
				if book.PublisherID != nil {
					ids = append(ids, *book.PublisherID)
				}
			}

			return ids
		}(),
	).Find(&publishers).Error; err != nil {
		return nil, err
	}

	publisherMap := make(map[int]model.Publisher, len(publishers))

	for _, publisher := range publishers {
		publisherMap[publisher.PublisherID] = publisher
	}

	// --------------------------------------------------
	// Query 4: Retrieve authors and book relationships.
	// --------------------------------------------------

	type bookAuthorRow struct {
		BookID     int    `gorm:"column:book_id"`
		AuthorID   int    `gorm:"column:author_id"`
		AuthorName string `gorm:"column:author_name"`
		Biography  string `gorm:"column:biography"`
	}

	var authorRows []bookAuthorRow

	err := db.Table("book_author AS ba").
		Select(`
			ba.book_id,
			a.author_id,
			a.author_name,
			a.biography
		`).
		Joins("INNER JOIN author AS a ON a.author_id = ba.author_id").
		Where("ba.book_id IN ?", bookIDs).
		Order("ba.book_id ASC, a.author_id ASC").
		Scan(&authorRows).Error

	if err != nil {
		return nil, err
	}

	authorsMap := make(map[int][]model.Author, len(books))
	authorIDsMap := make(map[int][]int, len(books))

	for _, row := range authorRows {
		authorsMap[row.BookID] = append(
			authorsMap[row.BookID],
			model.Author{
				AuthorID:   row.AuthorID,
				AuthorName: row.AuthorName,
				Biography:  row.Biography,
			},
		)

		authorIDsMap[row.BookID] = append(
			authorIDsMap[row.BookID],
			row.AuthorID,
		)
	}

	// --------------------------------------------------
	// Query 5: Retrieve physical copy availability summaries.
	// --------------------------------------------------

	type bookCopySummary struct {
		BookID              int        `gorm:"column:book_id"`
		AvailableBooks      int64      `gorm:"column:available_books"`
		TotalBooks          int64      `gorm:"column:total_books"`
		SoonestAvailability *time.Time `gorm:"column:soonest_availability"`
	}

	var copySummaries []bookCopySummary

	err = db.Table("book_copy AS bc").
		Select(`
		bc.book_id,

		COUNT(DISTINCT bc.copy_id) FILTER (
			WHERE bc.copy_status::text = 'AVAILABLE'
		) AS available_books,

		COUNT(DISTINCT bc.copy_id) AS total_books,

		MIN(l.due_date) FILTER (
			WHERE l.loan_id IS NOT NULL
		) AS soonest_availability
	`).
		Joins(`
		LEFT JOIN loan AS l
			ON l.copy_id = bc.copy_id
			AND l.status::text IN ('BORROWED', 'OVERDUE')
	`).
		Where("bc.book_id IN ?", bookIDs).
		Group("bc.book_id").
		Scan(&copySummaries).Error

	if err != nil {
		return nil, err
	}

	copyMap := make(map[int]bookCopySummary, len(copySummaries))

	for _, summary := range copySummaries {
		copyMap[summary.BookID] = summary
	}

	// --------------------------------------------------
	// Populate book records.
	// --------------------------------------------------

	for i := range books {
		book := &books[i]

		// Category.
		if book.CategoryID != nil {
			if category, exists := categoryMap[*book.CategoryID]; exists {
				book.Category = &category
			}
		}

		// Publisher.
		if book.PublisherID != nil {
			if publisher, exists := publisherMap[*book.PublisherID]; exists {
				book.Publisher = &publisher
			}
		}

		// Authors.
		book.Authors = authorsMap[book.BookID]

		if book.Authors == nil {
			book.Authors = []model.Author{}
		}

		// Author IDs.
		book.AuthorIDs = authorIDsMap[book.BookID]

		// Copy availability.
		if summary, exists := copyMap[book.BookID]; exists {
			book.AvailableBooks = summary.AvailableBooks
			book.TotalBooks = summary.TotalBooks

			book.IsAvailable = summary.AvailableBooks > 0

			// Only provide an estimated date when no copy is available.
			if !book.IsAvailable {
				book.SoonestAvailability = summary.SoonestAvailability
			}
		} else {
			book.AvailableBooks = 0
			book.TotalBooks = 0
			book.IsAvailable = false
			book.SoonestAvailability = nil
		}
	}

	return books, nil
}

func GetBookByID(
	db *gorm.DB,
	bookID int,
) (model.Book, error) {
	if db == nil || bookID <= 0 {
		return model.Book{}, gorm.ErrInvalidData
	}

	type bookDetailRow struct {
		BookID          int       `gorm:"column:book_id"`
		CategoryID      *int      `gorm:"column:category_id"`
		ISBN            *string   `gorm:"column:isbn"`
		Title           string    `gorm:"column:title"`
		Edition         *string   `gorm:"column:edition"`
		PublisherID     *int      `gorm:"column:publisher_id"`
		PublicationYear *int      `gorm:"column:publication_year"`
		Language        string    `gorm:"column:language"`
		Description     *string   `gorm:"column:description"`
		CreatedAt       time.Time `gorm:"column:created_at"`
		UpdatedAt       time.Time `gorm:"column:updated_at"`

		CategoryInfoID          *int    `gorm:"column:category_info_id"`
		CategoryInfoName        *string `gorm:"column:category_info_name"`
		CategoryInfoDescription *string `gorm:"column:category_info_description"`

		PublisherInfoID      *int    `gorm:"column:publisher_info_id"`
		PublisherInfoName    *string `gorm:"column:publisher_info_name"`
		PublisherInfoAddress *string `gorm:"column:publisher_info_address"`
		PublisherInfoContact *string `gorm:"column:publisher_info_contact_number"`

		AvailableBooks      int64      `gorm:"column:available_books"`
		TotalBooks          int64      `gorm:"column:total_books"`
		SoonestAvailability *time.Time `gorm:"column:soonest_availability"`
	}

	var row bookDetailRow

	// Query 1: Retrieve the book, category, publisher,
	// and physical copy availability.
	err := db.Raw(`
		SELECT
			b.book_id,
			b.category_id,
			b.isbn,
			b.title,
			b.edition,
			b.publisher_id,
			b.publication_year,
			b.language,
			b.description,
			b.created_at,
			b.updated_at,

			c.category_id AS category_info_id,
			c.category_name AS category_info_name,
			c.description AS category_info_description,

			p.publisher_id AS publisher_info_id,
			p.publisher_name AS publisher_info_name,
			p.address AS publisher_info_address,
			p.contact_number AS publisher_info_contact_number,

			COALESCE(copy_summary.available_books, 0)
				AS available_books,

			COALESCE(copy_summary.total_books, 0)
				AS total_books,

			CASE
				WHEN COALESCE(copy_summary.available_books, 0) = 0
				THEN copy_summary.soonest_availability
				ELSE NULL
			END AS soonest_availability

		FROM book AS b

		LEFT JOIN category AS c
			ON c.category_id = b.category_id

		LEFT JOIN publisher AS p
			ON p.publisher_id = b.publisher_id

		LEFT JOIN (
			SELECT
				bc.book_id,

				COUNT(*) FILTER (
					WHERE bc.copy_status::text = 'AVAILABLE'
				) AS available_books,

				COUNT(*) AS total_books,

				MIN(l.due_date) FILTER (
					WHERE l.loan_id IS NOT NULL
				) AS soonest_availability

			FROM book_copy AS bc

			LEFT JOIN loan AS l
				ON l.copy_id = bc.copy_id
				AND l.status::text IN ('BORROWED', 'OVERDUE')

			GROUP BY bc.book_id
		) AS copy_summary
			ON copy_summary.book_id = b.book_id

		WHERE b.book_id = ?
	`, bookID).Scan(&row).Error

	if err != nil {
		return model.Book{}, err
	}

	if row.BookID == 0 {
		return model.Book{}, gorm.ErrRecordNotFound
	}

	// Construct the book model.
	book := model.Book{
		BookID:              row.BookID,
		CategoryID:          row.CategoryID,
		ISBN:                row.ISBN,
		Title:               row.Title,
		Edition:             row.Edition,
		PublisherID:         row.PublisherID,
		PublicationYear:     row.PublicationYear,
		Language:            row.Language,
		Description:         row.Description,
		CreatedAt:           row.CreatedAt,
		UpdatedAt:           row.UpdatedAt,
		AvailableBooks:      row.AvailableBooks,
		TotalBooks:          row.TotalBooks,
		SoonestAvailability: row.SoonestAvailability,
	}

	// Populate category information.
	if row.CategoryInfoID != nil {
		book.Category = &model.Category{
			CategoryID: *row.CategoryInfoID,
		}

		if row.CategoryInfoName != nil {
			book.Category.CategoryName = *row.CategoryInfoName
		}

		if row.CategoryInfoDescription != nil {
			book.Category.Description = *row.CategoryInfoDescription
		}
	}

	// Populate publisher information.
	if row.PublisherInfoID != nil {
		book.Publisher = &model.Publisher{
			PublisherID: *row.PublisherInfoID,
		}

		if row.PublisherInfoName != nil {
			book.Publisher.PublisherName = *row.PublisherInfoName
		}

		if row.PublisherInfoAddress != nil {
			book.Publisher.Address = *row.PublisherInfoAddress
		}

		if row.PublisherInfoContact != nil {
			book.Publisher.ContactNumber = *row.PublisherInfoContact
		}
	}

	// Query 2: Retrieve authors.
	err = db.Raw(`
		SELECT
			a.author_id,
			a.author_name,
			a.biography
		FROM book_author AS ba
		INNER JOIN author AS a
			ON a.author_id = ba.author_id
		WHERE ba.book_id = ?
		ORDER BY a.author_id ASC
	`, bookID).Scan(&book.Authors).Error

	if err != nil {
		return model.Book{}, err
	}

	if book.Authors == nil {
		book.Authors = []model.Author{}
	}

	// Populate legacy author IDs.
	book.AuthorIDs = make([]int, 0, len(book.Authors))

	for _, author := range book.Authors {
		book.AuthorIDs = append(
			book.AuthorIDs,
			author.AuthorID,
		)
	}

	return book, nil
}

// GetBookAuthorIDs retrieves the authors linked to a book.
func GetBookAuthorIDs(db *gorm.DB, bookID int) ([]int, error) {
	var authorIDs []int

	err := db.Table("book_author").
		Where("book_id = ?", bookID).
		Order("author_id ASC").
		Pluck("author_id", &authorIDs).Error
	if err != nil {
		return nil, err
	}

	// Return an empty array rather than null when there are no authors.
	if authorIDs == nil {
		authorIDs = []int{}
	}

	return authorIDs, nil
}

// SetBookAuthors replaces all author relationships for a book.
// Call this inside a transaction.
func SetBookAuthors(db *gorm.DB, bookID int, authorIDs []int) error {
	if err := db.Table("book_author").
		Where("book_id = ?", bookID).
		Delete(map[string]interface{}{}).Error; err != nil {
		return err
	}

	seen := make(map[int]struct{}, len(authorIDs))

	for _, authorID := range authorIDs {
		if authorID <= 0 {
			return errors.New("author IDs must be positive")
		}

		if _, exists := seen[authorID]; exists {
			continue
		}
		seen[authorID] = struct{}{}

		if err := db.Table("book_author").Create(map[string]interface{}{
			"book_id":   bookID,
			"author_id": authorID,
		}).Error; err != nil {
			return err
		}
	}

	return nil
}

// UpdateBook updates editable book fields.
// Call this inside a transaction.
func UpdateBook(db *gorm.DB, bookID int, updates map[string]interface{}) error {
	result := db.Model(&model.Book{}).
		Where("book_id = ?", bookID).
		Updates(updates)

	if result.Error != nil {
		return result.Error
	}

	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}

	return nil
}

// DeleteBook deletes a book record.
// The book_author rows are expected to cascade through the FK.
func DeleteBook(db *gorm.DB, bookID int) error {
	result := db.Delete(&model.Book{}, bookID)

	if result.Error != nil {
		return result.Error
	}

	if result.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}

	return nil
}

func BookISBNExists(db *gorm.DB, isbn string) (bool, error) {
	var count int64

	normalizedISBN := strings.ReplaceAll(strings.TrimSpace(isbn), "-", "")

	err := db.Model(&model.Book{}).
		Where(
			"REPLACE(TRIM(isbn), '-', '') = ?",
			normalizedISBN,
		).
		Count(&count).Error
	if err != nil {
		return false, err
	}

	return count > 0, nil
}

type BookCatalogSummary struct {
	TotalTitles     int64 `json:"total_titles"`
	TotalCopies     int64 `json:"total_copies"`
	AvailableCopies int64 `json:"available_copies"`
	BorrowedCopies  int64 `json:"borrowed_copies"`
	ReservedCopies  int64 `json:"reserved_copies"`
	OverdueLoans    int64 `json:"overdue_loans"`
	ReservationsDue int64 `json:"reservations_due"`
}

func GetBookCatalogSummary(db *gorm.DB) (BookCatalogSummary, error) {
	var summary BookCatalogSummary

	err := db.Raw(`
        SELECT
    (SELECT COUNT(*)
     FROM book) AS total_titles,

    (SELECT COUNT(*)
     FROM book_copy) AS total_copies,

    (SELECT COUNT(*)
     FROM book_copy
     WHERE copy_status::text = 'AVAILABLE') AS available_copies,

    (SELECT COUNT(*)
     FROM book_copy
     WHERE copy_status::text = 'BORROWED') AS borrowed_copies,

    (SELECT COUNT(*)
     FROM book_copy
     WHERE copy_status::text = 'RESERVED') AS reserved_copies,

    (SELECT COUNT(*)
     FROM loan
     WHERE status::text = 'OVERDUE'
        OR (
            status::text = 'BORROWED'
            AND due_date < CURRENT_DATE
        )) AS overdue_loans,

    (SELECT COUNT(*)
     FROM reservation
     WHERE status::text IN ('PENDING', 'NOTIFIED')
       AND expiry_date <= CURRENT_DATE) AS reservations_due;
    `).Scan(&summary).Error

	if err != nil {
		return BookCatalogSummary{}, err
	}

	return summary, nil
}
