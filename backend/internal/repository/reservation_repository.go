// internal/repository/reservation_repository.go

package repository

import (
	"errors"
	"time"

	model "backend/internal/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func CreateReservation(
	tx *gorm.DB,
	reservation *model.Reservation,
) error {
	return tx.Create(reservation).Error
}

type MyReservationItem struct {
	model.Reservation `gorm:"embedded"`

	BookTitle            string     `json:"book_title" gorm:"column:book_title"`
	CopyStatus           *string    `json:"copy_status" gorm:"column:copy_status"`
	AvailableBooks       int64      `json:"available_books" gorm:"column:available_books"`
	TotalBooks           int64      `json:"total_books" gorm:"column:total_books"`
	SoonestAvailableDate *time.Time `json:"soonest_available_date" gorm:"column:soonest_available_date"`
}

func GetMyReservations(
	db *gorm.DB,
	userID int,
) ([]MyReservationItem, error) {
	var reservations []MyReservationItem

	err := db.Raw(`
		SELECT
			r.*,
			b.title AS book_title,
			bc.copy_status AS copy_status,

			(
				SELECT COUNT(*)
				FROM book_copy AS available_bc
				WHERE available_bc.book_id = r.book_id
				  AND available_bc.copy_status = 'AVAILABLE'
			) AS available_books,

			(
				SELECT COUNT(*)
				FROM book_copy AS total_bc
				WHERE total_bc.book_id = r.book_id
			) AS total_books,

			CASE
				WHEN r.status <> 'PENDING' THEN NULL

				WHEN EXISTS (
					SELECT 1
					FROM book_copy AS available_bc
					WHERE available_bc.book_id = r.book_id
					  AND available_bc.copy_status = 'AVAILABLE'
				) THEN CURRENT_DATE

				ELSE (
					SELECT MIN(l.due_date::date)
					FROM loan AS l
					INNER JOIN book_copy AS loan_bc
						ON loan_bc.copy_id = l.copy_id
					WHERE loan_bc.book_id = r.book_id
					  AND l.status IN ('BORROWED', 'OVERDUE')
					  AND l.return_date IS NULL
					  AND l.due_date >= CURRENT_DATE
				)
			END AS soonest_available_date

		FROM reservation AS r

		LEFT JOIN book AS b
			ON b.book_id = r.book_id

		LEFT JOIN book_copy AS bc
			ON bc.copy_id = r.copy_id

		WHERE r.user_id = ?

		ORDER BY r.created_at DESC, r.reservation_id DESC

		LIMIT 25
	`, userID).Scan(&reservations).Error

	if err != nil {
		return nil, err
	}

	if reservations == nil {
		reservations = []MyReservationItem{}
	}

	return reservations, nil
}

// LockReservationByID must be called inside a transaction.
func LockReservationByID(
	tx *gorm.DB,
	reservationID int64,
) (model.Reservation, error) {
	var reservation model.Reservation

	err := tx.
		Clauses(clause.Locking{Strength: "UPDATE"}).
		Where("reservation_id = ?", reservationID).
		First(&reservation).Error

	return reservation, err
}

// LockAvailableCopyForBook picks one available copy and locks it.
// SKIP LOCKED prevents concurrent approvals from selecting the same copy.
func LockAvailableCopyForBook(
	tx *gorm.DB,
	bookID int,
) (model.BookCopy, error) {
	var copy model.BookCopy

	err := tx.
		Clauses(clause.Locking{
			Strength: "UPDATE",
			Options:  "SKIP LOCKED",
		}).
		Where("book_id = ? AND copy_status = ?", bookID, "AVAILABLE").
		Order("copy_id ASC").
		First(&copy).Error

	return copy, err
}

func MarkCopyReserved(
	tx *gorm.DB,
	copyID int,
) error {
	result := tx.
		Model(&model.BookCopy{}).
		Where("copy_id = ? AND copy_status = ?", copyID, "AVAILABLE").
		Update("copy_status", "RESERVED")

	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("copy is no longer available")
	}

	return nil
}

func MarkCopyAvailable(
	tx *gorm.DB,
	copyID int,
) error {
	result := tx.
		Model(&model.BookCopy{}).
		Where("copy_id = ? AND copy_status = ?", copyID, "RESERVED").
		Update("copy_status", "AVAILABLE")

	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("reserved copy could not be released")
	}

	return nil
}

// ApproveReservation assigns the copy and starts the 3-day pickup window.
// Call inside the same transaction that marks the copy RESERVED.
func ApproveReservation(
	tx *gorm.DB,
	reservationID int64,
	copyID int,
) error {
	result := tx.Exec(`
		UPDATE reservation
		SET status = 'NOTIFIED',
		    copy_id = ?,
		    expiry_date = CURRENT_TIMESTAMP + INTERVAL '3 days'
		WHERE reservation_id = ?
		  AND status = 'PENDING'
	`, copyID, reservationID)

	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("reservation is no longer pending")
	}

	return nil
}

func CancelReservation(
	tx *gorm.DB,
	reservationID int64,
) error {
	result := tx.Exec(`
		UPDATE reservation
		SET status = 'CANCELLED'
		WHERE reservation_id = ?
		  AND status IN ('PENDING', 'NOTIFIED')
	`, reservationID)

	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errors.New("reservation is not active")
	}

	return nil
}

type ReservationCreatedDetails struct {
	ReservationID       int64   `gorm:"column:reservation_id"`
	BookID              int     `gorm:"column:book_id"`
	BookTitle           string  `gorm:"column:book_title"`
	UserID              int     `gorm:"column:user_id"`
	RealName            string  `gorm:"column:real_name"`
	PreferredPickupDate string  `gorm:"column:preferred_pickup_date"`
	Notes               *string `gorm:"column:notes"`
	Status              string  `gorm:"column:status"`
	QueuePosition       *int    `gorm:"column:queue_position"`
}

func GetCreatedReservationDetails(
	db *gorm.DB,
	reservationID int64,
) (ReservationCreatedDetails, error) {
	var details ReservationCreatedDetails

	err := db.Raw(`
		
SELECT
    r.reservation_id,
    r.book_id,
    b.title AS book_title,
    r.user_id,

    COALESCE(
        NULLIF(
            TRIM(CONCAT_WS(' ',
                NULLIF(TRIM(up.first_name), ''),
                NULLIF(TRIM(up.middle_name), ''),
                NULLIF(TRIM(up.last_name), ''),
                NULLIF(TRIM(up.suffix_extension), '')
            )),
            ''
        ),
        NULLIF(
            TRIM(CONCAT_WS(' ',
                NULLIF(TRIM(pcr.first_name), ''),
                NULLIF(TRIM(pcr.middle_name), ''),
                NULLIF(TRIM(pcr.last_name), ''),
                NULLIF(TRIM(pcr.suffix_extension), '')
            )),
            ''
        ),
        ''
    ) AS real_name,

    r.preferred_pickup_date,
    r.reason AS notes,
    r.status,
    r.queue_position

FROM reservation r
JOIN book b
    ON b.book_id = r.book_id

LEFT JOIN user_profile up
    ON up.user_id = r.user_id

LEFT JOIN LATERAL (
    SELECT
        p.first_name,
        p.middle_name,
        p.last_name,
        p.suffix_extension
    FROM profile_change_request p
    WHERE p.user_id = r.user_id
      AND p.status = 'PENDING'
    ORDER BY
        p.created_at DESC,
        p.change_request_id DESC
    LIMIT 1
) pcr ON TRUE

WHERE r.reservation_id = ?

	`, reservationID).Scan(&details).Error

	return details, err
}

type ReservationQueueItem struct {
	ReservationID       int64      `json:"reservation_id" gorm:"column:reservation_id"`
	BookID              int        `json:"book_id" gorm:"column:book_id"`
	BookTitle           string     `json:"book_title" gorm:"column:book_title"`
	ISBN                *string    `json:"isbn" gorm:"column:isbn"`
	UserID              int        `json:"user_id" gorm:"column:user_id"`
	BorrowerName        string     `json:"borrower_name" gorm:"column:borrower_name"`
	CopyID              *int       `json:"copy_id" gorm:"column:copy_id"`
	ReservationDate     time.Time  `json:"reservation_date" gorm:"column:reservation_date"`
	PreferredPickupDate time.Time  `json:"preferred_pickup_date" gorm:"column:preferred_pickup_date"`
	Status              string     `json:"status" gorm:"column:status"`
	Reason              *string    `json:"reason" gorm:"column:reason"`
	QueuePosition       *int       `json:"queue_position" gorm:"column:queue_position"`
	ExpiryDate          *time.Time `json:"expiry_date" gorm:"column:expiry_date"`
	CreatedAt           time.Time  `json:"created_at" gorm:"column:created_at"`
	RoleID              int        `json:"role_id" gorm:"column:role_id"`
	Role                string     `json:"role" gorm:"column:role"`
	InstitutionalID     *string    `json:"institutional_id" gorm:"column:institutional_id"`
	IsCopyAvailable     bool       `json:"is_copy_available" gorm:"column:is_copy_available"`
}

func GetReservationQueue(db *gorm.DB) ([]ReservationQueueItem, error) {
	var reservations []ReservationQueueItem

	err := db.Raw(`
		SELECT
			r.reservation_id,
			r.book_id,
			b.title AS book_title,
			b.isbn AS isbn,
			r.user_id,
			u.role_id AS role_id,
			ur.role_name AS role,

			COALESCE(
				NULLIF(up.institutional_id, ''),
				pcr.institutional_id
			) AS institutional_id,

			COALESCE(
				NULLIF(
					TRIM(CONCAT_WS(' ',
						NULLIF(TRIM(up.first_name), ''),
						NULLIF(TRIM(up.middle_name), ''),
						NULLIF(TRIM(up.last_name), ''),
						NULLIF(TRIM(up.suffix_extension), '')
					)),
					''
				),
				NULLIF(
					TRIM(CONCAT_WS(' ',
						NULLIF(TRIM(pcr.first_name), ''),
						NULLIF(TRIM(pcr.middle_name), ''),
						NULLIF(TRIM(pcr.last_name), ''),
						NULLIF(TRIM(pcr.suffix_extension), '')
					)),
					''
				),
				''
			) AS borrower_name,

			r.copy_id,
			r.reservation_date,
			r.preferred_pickup_date,
			r.status,
			r.reason,
			r.queue_position,
			r.expiry_date,
			r.created_at,

			CASE
				WHEN r.status = 'PENDING' THEN EXISTS (
					SELECT 1
					FROM book_copy bc
					WHERE bc.book_id = r.book_id
					  AND bc.copy_status = 'AVAILABLE'
				)

				WHEN r.status = 'NOTIFIED' THEN EXISTS (
					SELECT 1
					FROM book_copy bc
					WHERE bc.copy_id = r.copy_id
					  AND bc.copy_status = 'RESERVED'
				)

				ELSE FALSE
			END AS is_copy_available

		FROM reservation r
		JOIN book b
			ON b.book_id = r.book_id
		JOIN "user" u
			ON u.user_id = r.user_id
		JOIN user_role ur
			ON ur.role_id = u.role_id

		LEFT JOIN user_profile up
			ON up.user_id = r.user_id

		LEFT JOIN LATERAL (
			SELECT
				p.first_name,
				p.middle_name,
				p.last_name,
				p.suffix_extension,
				p.institutional_id
			FROM profile_change_request p
			WHERE p.user_id = r.user_id
			  AND p.status = 'PENDING'
			ORDER BY
				p.created_at DESC,
				p.change_request_id DESC
			LIMIT 1
		) pcr ON TRUE

		WHERE r.status IN ('PENDING', 'NOTIFIED', 'CANCELLED', 'COMPLETED')

		ORDER BY
			r.reservation_date ASC,
			r.reservation_id ASC
	`).Scan(&reservations).Error

	if reservations == nil {
		reservations = []ReservationQueueItem{}
	}

	return reservations, err
}

// GetReservationBookID retrieves the book ID without acquiring a row lock.
// The caller must subsequently lock the book before locking the reservation.
func GetReservationBookID(
	tx *gorm.DB,
	reservationID int64,
) (int, error) {
	var bookID int

	err := tx.Model(&model.Reservation{}).
		Select("book_id").
		Where("reservation_id = ?", reservationID).
		Scan(&bookID).Error

	if err != nil {
		return 0, err
	}

	if bookID == 0 {
		return 0, gorm.ErrRecordNotFound
	}

	return bookID, nil
}

// LockBookForQueue serializes queue mutations for a specific book.
// Must be called inside the transaction before locking reservations
// belonging to that book.
func LockBookForQueue(
	tx *gorm.DB,
	bookID int,
) error {
	var lockedBookID int

	err := tx.Raw(`
		SELECT book_id
		FROM book
		WHERE book_id = ?
		FOR UPDATE
	`, bookID).Scan(&lockedBookID).Error

	if err != nil {
		return err
	}

	if lockedBookID == 0 {
		return gorm.ErrRecordNotFound
	}

	return nil
}

// RecalculateQueuePositions assigns contiguous positions to all PENDING
// reservations for the specified book using deterministic FIFO ordering.
//
// Must be called inside a transaction while the book row is locked.
func RecalculateQueuePositions(
	tx *gorm.DB,
	bookID int,
) error {
	return tx.Exec(`
		WITH ranked AS (
			SELECT
				reservation_id,
				ROW_NUMBER() OVER (
					ORDER BY reservation_date ASC, reservation_id ASC
				) AS new_position
			FROM reservation
			WHERE book_id = ?
			  AND status = 'PENDING'
		)
		UPDATE reservation AS r
		SET queue_position = ranked.new_position
		FROM ranked
		WHERE r.reservation_id = ranked.reservation_id
		  AND r.queue_position IS DISTINCT FROM ranked.new_position
	`, bookID).Error
}
