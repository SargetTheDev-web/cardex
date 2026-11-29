// internal/repository/loan_repository.go

package repository

import (
	model "backend/internal/models"
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type BorrowerAccount struct {
	UserID         int        `gorm:"column:user_id"`
	StatusCode     string     `gorm:"column:status_code"`
	RoleCode       string     `gorm:"column:role_code"`
	ExpirationDate *time.Time `gorm:"column:expiration_date"`
}

func GetBorrowerAccount(tx *gorm.DB, userID int) (BorrowerAccount, error) {
	var account BorrowerAccount

	err := tx.Table(`"user" AS u`).
		Select(`
			u.user_id,
			s.status_code,
			r.role_code,
			u.expiration_date
		`).
		Joins("JOIN user_status s ON s.status_id = u.status_id").
		Joins("JOIN user_role r ON r.role_id = u.role_id").
		Where("u.user_id = ?", userID).
		First(&account).Error

	return account, err
}

type LockedBookCopy struct {
	CopyID     int     `gorm:"column:copy_id"`
	BookID     int     `gorm:"column:book_id"`
	Barcode    *string `gorm:"column:barcode"`
	CopyStatus string  `gorm:"column:copy_status"`
}

func LockBookCopyByBarcode(
	tx *gorm.DB,
	barcode string,
) (LockedBookCopy, error) {
	var copy LockedBookCopy

	err := tx.Table("book_copy").
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("barcode = ?", barcode).
		First(&copy).Error

	return copy, err
}

func GetDatabaseCurrentDate(tx *gorm.DB) (time.Time, error) {
	var result struct {
		CurrentDate time.Time `gorm:"column:current_date"`
	}

	err := tx.Raw("SELECT CURRENT_DATE AS current_date").
		Scan(&result).Error

	return result.CurrentDate, err
}

func CreateLoan(tx *gorm.DB, loan *model.Loan) error {
	return tx.Create(loan).Error
}

func MarkCopyBorrowed(tx *gorm.DB, copyID int) error {
	result := tx.Table("book_copy").
		Where("copy_id = ? AND copy_status = 'AVAILABLE'", copyID).
		Update("copy_status", "BORROWED")

	if result.Error != nil {
		return result.Error
	}

	if result.RowsAffected != 1 {
		return gorm.ErrRecordNotFound
	}

	return nil
}

type RecentTransaction struct {
	LoanID     int64      `json:"loan_id"`
	UserID     int        `json:"user_id"`
	BookTitle  string     `json:"book_title"`
	ISBN       *string    `json:"isbn"`
	Borrower   string     `json:"borrower"`
	Status     string     `json:"status"`
	LoanDate   time.Time  `json:"loan_date"`
	DueDate    time.Time  `json:"due_date"`
	ReturnDate *time.Time `json:"return_date,omitempty"`
	Barcode    string     `json:"barcode"`
}

func GetRecentTransactions(
	db *gorm.DB,
) ([]RecentTransaction, error) {
	transactions := make([]RecentTransaction, 0)

	const query = `
		SELECT
			l.loan_id,
			l.user_id,
			b.title AS book_title,
			b.isbn AS isbn,
			COALESCE(
				NULLIF(
					BTRIM(
						CONCAT_WS(
							' ',
							NULLIF(BTRIM(up.first_name), ''),
							NULLIF(BTRIM(up.middle_name), ''),
							NULLIF(BTRIM(up.last_name), ''),
							NULLIF(BTRIM(up.suffix_extension), '')
						)
					),
					''
				),
				NULLIF(u.username, ''),
				NULLIF(u.email_address, ''),
				CONCAT('User #', l.user_id)
			) AS borrower,
			CASE
				WHEN l.status::text = 'BORROWED'
				     AND l.due_date < CURRENT_DATE
					THEN 'OVERDUE'
				ELSE l.status::text
			END AS status,
			l.loan_date,
			l.due_date,
			l.return_date,
			COALESCE(bc.barcode, '') AS barcode
		FROM loan l
		INNER JOIN book_copy bc
			ON bc.copy_id = l.copy_id
		INNER JOIN book b
			ON b.book_id = bc.book_id
		INNER JOIN "user" u
			ON u.user_id = l.user_id
		LEFT JOIN user_profile up
			ON up.user_id = u.user_id
		ORDER BY
			COALESCE(l.return_date::timestamp, l.created_at) DESC,
			l.loan_id DESC
	`

	if err := db.Raw(query).Scan(&transactions).Error; err != nil {
		return nil, err
	}

	return transactions, nil
}

type MyLoanAuthor struct {
	AuthorID   int    `json:"author_id"`
	AuthorName string `json:"author_name"`
}

type MyLoan struct {
	LoanID       int64      `json:"loan_id" gorm:"column:loan_id"`
	BookTitle    string     `json:"book_title" gorm:"column:book_title"`
	CopyID       int        `json:"copy_id" gorm:"column:copy_id"`
	Barcode      string     `json:"barcode" gorm:"column:barcode"`
	CopyStatus   string     `json:"copy_status" gorm:"column:copy_status"`
	LoanDate     time.Time  `json:"loan_date" gorm:"column:loan_date"`
	DueDate      time.Time  `json:"due_date" gorm:"column:due_date"`
	ReturnDate   *time.Time `json:"return_date,omitempty" gorm:"column:return_date"`
	RenewalCount int        `json:"renewal_count" gorm:"column:renewal_count"`
	Status       string     `json:"status" gorm:"column:status"`
	CreatedAt    time.Time  `json:"created_at" gorm:"column:created_at"`
	ISBN         string     `json:"isbn" gorm:"column:isbn"`

	AuthorsJSON []byte         `json:"-" gorm:"column:authors_json"`
	Authors     []MyLoanAuthor `json:"authors" gorm:"-"`
}

func GetMyLoans(db *gorm.DB, userID int) ([]MyLoan, error) {
	var loans []MyLoan

	if userID <= 0 {
		return nil, gorm.ErrInvalidData
	}

	err := db.
		Table("loan AS l").
		Select(`
			l.loan_id,
			b.title AS book_title,
			b.isbn AS isbn,
			l.copy_id,
			COALESCE(bc.barcode, '') AS barcode,
			bc.copy_status,
			l.loan_date,
			l.due_date,
			l.return_date,
			l.renewal_count,
			l.status,
			l.created_at,
			COALESCE(author_data.authors_json, '[]'::jsonb) AS authors_json
		`).
		Joins("INNER JOIN book_copy AS bc ON bc.copy_id = l.copy_id").
		Joins("INNER JOIN book AS b ON b.book_id = bc.book_id").
		Joins(`
			LEFT JOIN LATERAL (
				SELECT JSONB_AGG(
					JSONB_BUILD_OBJECT(
						'author_id', a.author_id,
						'author_name', a.author_name
					)
					ORDER BY a.author_name, a.author_id
				) AS authors_json
				FROM book_author AS ba
				INNER JOIN author AS a
					ON a.author_id = ba.author_id
				WHERE ba.book_id = b.book_id
			) AS author_data ON TRUE
		`).
		Where("l.user_id = ?", userID).
		Order("l.created_at DESC, l.loan_id DESC").
		Limit(100).
		Scan(&loans).Error

	if err != nil {
		return nil, err
	}

	for i := range loans {
		loans[i].Authors = make([]MyLoanAuthor, 0)

		if len(loans[i].AuthorsJSON) > 0 {
			if err := json.Unmarshal(
				loans[i].AuthorsJSON,
				&loans[i].Authors,
			); err != nil {
				return nil, err
			}
		}
	}

	if loans == nil {
		loans = make([]MyLoan, 0)
	}

	return loans, nil
}
