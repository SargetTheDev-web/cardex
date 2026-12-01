// internal/service/reservation_service.go

package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	model "backend/internal/models"
	"backend/internal/repository"

	"gorm.io/gorm"
)

var (
	ErrInvalidReservationRequest = errors.New("invalid reservation request")
	ErrReservationNotFound       = errors.New("reservation not found")
	ErrReservationNotActive      = errors.New("reservation is not active")
	ErrReservationConflict       = errors.New("user already has an active reservation for this book")
	ErrNoAvailableCopy           = errors.New("no available copy for this book")
	ErrReservationNotNextInQueue = errors.New("reservation is not next in the queue")
	ErrReservationLimitReached   = errors.New(
		"maximum active reservations reached",
	)
	ErrActiveLoanForBook = errors.New(
		"you already have an active loan for this book",
	)
)

type CreateReservationInput struct {
	BookID              int    `json:"book_id" binding:"required,gt=0"`
	PreferredPickupDate string `json:"preferred_pickup_date" binding:"required"`
	Notes               string `json:"notes"`
}

type CreateReservationResult struct {
	Data    repository.ReservationCreatedDetails
	Message string
}

type ReservationResult struct {
	Reservation model.Reservation `json:"reservation"`
	Message     string            `json:"message"`
}

func CreateReservation(
	db *gorm.DB,
	userID int,
	input CreateReservationInput,
	ip string,
	userAgent string,
) (*CreateReservationResult, error) {
	notes := strings.TrimSpace(input.Notes)

	if db == nil || userID <= 0 || input.BookID <= 0 {
		return nil, ErrInvalidReservationRequest
	}

	pickupDate, err := time.Parse(
		"2006-01-02",
		strings.TrimSpace(input.PreferredPickupDate),
	)
	if err != nil {
		return nil, ErrInvalidReservationRequest
	}

	var result model.Reservation

	err = db.Transaction(func(tx *gorm.DB) error {
		// Lock the user's account row to serialize concurrent
		// reservation requests from the same user.
		var lockedUserID int

		if err := tx.Raw(`
			SELECT user_id
			FROM "user"
			WHERE user_id = ?
			FOR UPDATE
		`, userID).Scan(&lockedUserID).Error; err != nil {
			return err
		}

		if lockedUserID == 0 {
			return ErrBorrowerNotEligible
		}

		// Lock the book row to serialize queue modifications
		// for the same book across different users.
		var lockedBookID int

		if err := tx.Raw(`
			SELECT book_id
			FROM book
			WHERE book_id = ?
			FOR UPDATE
		`, input.BookID).Scan(&lockedBookID).Error; err != nil {
			return err
		}

		if lockedBookID == 0 {
			return ErrInvalidReservationRequest
		}

		// Validate the borrower's account.
		account, err := repository.GetBorrowerAccount(tx, userID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrBorrowerNotEligible
			}
			return err
		}

		if account.StatusCode != "ACTIVE" ||
			(account.ExpirationDate != nil &&
				!account.ExpirationDate.After(time.Now())) {
			return ErrBorrowerNotEligible
		}

		switch account.RoleCode {
		case "STUDENT", "FACULTY":
		default:
			return ErrBorrowerNotEligible
		}

		// Prevent reservation when the borrower already has
		// an active loan for the same book.
		var hasActiveLoan bool

		if err := tx.Raw(`
			SELECT EXISTS (
				SELECT 1
				FROM loan AS l
				INNER JOIN book_copy AS bc
					ON bc.copy_id = l.copy_id
				WHERE l.user_id = ?
				  AND bc.book_id = ?
				  AND l.status IN ('BORROWED', 'OVERDUE')
				  AND l.return_date IS NULL
			)
		`, userID, input.BookID).Scan(&hasActiveLoan).Error; err != nil {
			return fmt.Errorf("check existing active loan: %w", err)
		}

		if hasActiveLoan {
			return ErrActiveLoanForBook
		}

		// Retrieve the configurable reservation limit.
		maxReservationsValue, err := repository.GetSystemParameter(
			tx,
			"MAX_RESERVATIONS_PER_USER",
		)
		if err != nil {
			return fmt.Errorf(
				"retrieve maximum reservations setting: %w",
				err,
			)
		}

		maxReservations, err := strconv.Atoi(
			strings.TrimSpace(maxReservationsValue),
		)
		if err != nil || maxReservations <= 0 {
			return fmt.Errorf(
				"invalid MAX_RESERVATIONS_PER_USER configuration: %q",
				maxReservationsValue,
			)
		}

		// Count the user's active reservations.
		var activeReservationCount int64

		if err := tx.Model(&model.Reservation{}).
			Where("user_id = ?", userID).
			Where("status IN ?", []string{
				"PENDING",
				"NOTIFIED",
			}).
			Count(&activeReservationCount).Error; err != nil {
			return err
		}

		if activeReservationCount >= int64(maxReservations) {
			return ErrReservationLimitReached
		}

		// Retrieve the book title.
		var book struct {
			Title string `gorm:"column:title"`
		}

		if err := tx.Table("book").
			Select("title").
			Where("book_id = ?", input.BookID).
			Take(&book).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrInvalidReservationRequest
			}
			return err
		}

		bookTitle := strings.TrimSpace(book.Title)
		if bookTitle == "" {
			return ErrInvalidReservationRequest
		}

		// Validate the preferred pickup date against the
		// database's current date.
		var today time.Time

		if err := tx.Raw(`SELECT CURRENT_DATE`).
			Scan(&today).Error; err != nil {
			return err
		}

		if pickupDate.Before(today) {
			return ErrInvalidReservationRequest
		}

		// Create the reservation first.
		// QueuePosition remains NULL temporarily inside
		// the transaction.
		reservation := model.Reservation{
			BookID:              input.BookID,
			UserID:              userID,
			PreferredPickupDate: pickupDate,
			Status:              "PENDING",
			QueuePosition:       nil,
		}

		if notes != "" {
			reservation.Reason = &notes
		}

		// Insert the reservation to obtain its ID.
		if err := repository.CreateReservation(
			tx,
			&reservation,
		); err != nil {
			return fmt.Errorf("create reservation: %w", err)
		}

		// Recalculate all pending queue positions.
		// The book row is already locked.
		if err := repository.RecalculateQueuePositions(
			tx,
			input.BookID,
		); err != nil {
			return fmt.Errorf(
				"recalculate reservation queue: %w",
				err,
			)
		}

		// Retrieve the queue position assigned to this reservation.
		var queuePosition int

		if err := tx.Model(&model.Reservation{}).
			Select("queue_position").
			Where("reservation_id = ?", reservation.ReservationID).
			Scan(&queuePosition).Error; err != nil {
			return fmt.Errorf(
				"retrieve reservation queue position: %w",
				err,
			)
		}

		if queuePosition < 1 {
			return errors.New(
				"failed to assign reservation queue position",
			)
		}

		reservation.QueuePosition = &queuePosition

		// Notify all active administrators and librarians.
		var staffIDs []int

		if err := tx.
			Table(`"user"`).
			Where(
				"role_id IN ? AND status_id = ?",
				[]int{1, 2, 3},
				3,
			).
			Pluck("user_id", &staffIDs).Error; err != nil {
			return err
		}

		referenceType := "RESERVATION"
		referenceID := reservation.ReservationID

		for _, staffID := range staffIDs {
			notification := model.Notification{
				UserID:  staffID,
				Type:    "RESERVATION",
				Channel: repository.NotificationChannelInApp,
				Subject: "New Reservation Request",
				Message: fmt.Sprintf(
					"A new reservation request for \"%s\" is waiting for review.",
					bookTitle,
				),
				IsRead:        false,
				ReferenceType: &referenceType,
				ReferenceID:   &referenceID,
			}

			if err := repository.CreateNotification(
				tx,
				&notification,
			); err != nil {
				return fmt.Errorf(
					"create staff reservation notification: %w",
					err,
				)
			}
		}

		// Record the reservation creation in the audit log.
		if err := writeCirculationAudit(
			tx,
			userID,
			"CREATE",
			fmt.Sprintf(
				"Created reservation ID %d for book ID %d; preferred pickup date %s",
				reservation.ReservationID,
				reservation.BookID,
				pickupDate.Format("2006-01-02"),
			),
			ip,
			userAgent,
		); err != nil {
			return err
		}

		result = reservation
		return nil
	})

	if err != nil {
		return nil, err
	}

	// Retrieve the created reservation details after commit.
	details, err := repository.GetCreatedReservationDetails(
		db,
		result.ReservationID,
	)
	if err != nil {
		return nil, err
	}

	return &CreateReservationResult{
		Data:    details,
		Message: "Reservation submitted successfully",
	}, nil
}

func ApproveReservation(
	db *gorm.DB,
	reservationID int64,
	staffID int,
	ip string,
	userAgent string,
) (*ReservationResult, error) {
	if db == nil || reservationID <= 0 || staffID <= 0 {
		return nil, ErrInvalidReservationRequest
	}

	var result model.Reservation

	err := db.Transaction(func(tx *gorm.DB) error {
		// Obtain the book ID without locking the reservation.
		bookID, err := repository.GetReservationBookID(
			tx,
			reservationID,
		)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReservationNotFound
			}
			return err
		}

		// Serialize all queue mutations for this book.
		if err := repository.LockBookForQueue(
			tx,
			bookID,
		); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReservationNotFound
			}
			return err
		}

		// Lock the reservation after acquiring the book lock.
		reservation, err := repository.LockReservationByID(
			tx,
			reservationID,
		)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReservationNotFound
			}
			return err
		}

		// Revalidate book association and status.
		if reservation.BookID != bookID {
			return ErrReservationNotFound
		}

		if reservation.Status != "PENDING" {
			return ErrReservationNotActive
		}

		// Enforce FIFO based on reservation_date and reservation_id.
		var earlierPending bool

		if err := tx.Raw(`
			SELECT EXISTS (
				SELECT 1
				FROM reservation
				WHERE book_id = ?
				  AND status = 'PENDING'
				  AND (
						reservation_date < ?
						OR (
							reservation_date = ?
							AND reservation_id < ?
						)
				  )
			)
		`,
			reservation.BookID,
			reservation.ReservationDate,
			reservation.ReservationDate,
			reservation.ReservationID,
		).Scan(&earlierPending).Error; err != nil {
			return err
		}

		if earlierPending {
			return ErrReservationNotNextInQueue
		}

		// Lock and retrieve an available copy.
		copy, err := repository.LockAvailableCopyForBook(
			tx,
			reservation.BookID,
		)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrNoAvailableCopy
			}
			return err
		}

		if err := repository.MarkCopyReserved(
			tx,
			copy.CopyID,
		); err != nil {
			return err
		}

		// Change reservation status and assign the copy.
		if err := repository.ApproveReservation(
			tx,
			reservation.ReservationID,
			copy.CopyID,
		); err != nil {
			return err
		}

		// Recalculate the remaining pending queue.
		if err := repository.RecalculateQueuePositions(
			tx,
			reservation.BookID,
		); err != nil {
			return err
		}

		if err := notifyReservationDecision(
			tx,
			&reservation,
			true,
			"",
		); err != nil {
			return err
		}

		if err := writeCirculationAudit(
			tx,
			staffID,
			"APPROVE",
			fmt.Sprintf(
				"Approved reservation ID %d for user ID %d; assigned copy ID %d",
				reservation.ReservationID,
				reservation.UserID,
				copy.CopyID,
			),
			ip,
			userAgent,
		); err != nil {
			return err
		}

		reservation.CopyID = &copy.CopyID
		reservation.Status = "NOTIFIED"
		result = reservation

		return nil
	})

	if err != nil {
		return nil, err
	}

	return &ReservationResult{
		Reservation: result,
		Message:     "Reservation approved; copy is ready for pickup",
	}, nil
}

type FulfillReservationInput struct {
	DueDate     string `json:"due_date" binding:"required"`
	BorrowNotes string `json:"borrow_notes"`
}

func GetMyReservations(
	db *gorm.DB,
	userID int,
) ([]repository.MyReservationItem, error) {
	if db == nil || userID <= 0 {
		return nil, ErrInvalidReservationRequest
	}

	return repository.GetMyReservations(db, userID)
}

func GetReservationQueue(db *gorm.DB) ([]repository.ReservationQueueItem, error) {
	if err := ExpireReservations(db); err != nil {
		return nil, err
	}

	return repository.GetReservationQueue(db)
}

func CancelMyReservation(
	db *gorm.DB,
	reservationID int64,
	userID int,
	ip string,
	userAgent string,
) error {
	if db == nil || reservationID <= 0 || userID <= 0 {
		return ErrInvalidReservationRequest
	}

	return db.Transaction(func(tx *gorm.DB) error {
		bookID, err := repository.GetReservationBookID(
			tx,
			reservationID,
		)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReservationNotFound
			}
			return err
		}

		if err := repository.LockBookForQueue(
			tx,
			bookID,
		); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReservationNotFound
			}
			return err
		}

		reservation, err := repository.LockReservationByID(
			tx,
			reservationID,
		)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReservationNotFound
			}
			return err
		}

		if reservation.BookID != bookID ||
			reservation.UserID != userID {
			return ErrReservationNotFound
		}

		if reservation.Status != "PENDING" &&
			reservation.Status != "NOTIFIED" {
			return ErrReservationNotActive
		}

		if reservation.CopyID != nil {
			if err := repository.MarkCopyAvailable(
				tx,
				*reservation.CopyID,
			); err != nil {
				return err
			}
		}

		if err := repository.CancelReservation(
			tx,
			reservationID,
		); err != nil {
			return err
		}

		// Recalculate the pending queue.
		if err := repository.RecalculateQueuePositions(
			tx,
			bookID,
		); err != nil {
			return err
		}

		return writeCirculationAudit(
			tx,
			userID,
			"UPDATE",
			fmt.Sprintf(
				"Cancelled reservation ID %d",
				reservationID,
			),
			ip,
			userAgent,
		)
	})
}

func RejectReservation(
	db *gorm.DB,
	reservationID int64,
	staffID int,
	rejectionReason string,
	ip string,
	userAgent string,
) error {
	rejectionReason = strings.TrimSpace(rejectionReason)

	if db == nil ||
		reservationID <= 0 ||
		staffID <= 0 ||
		rejectionReason == "" ||
		len([]rune(rejectionReason)) > 500 {
		return ErrInvalidReservationRequest
	}

	return db.Transaction(func(tx *gorm.DB) error {
		bookID, err := repository.GetReservationBookID(
			tx,
			reservationID,
		)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReservationNotFound
			}
			return err
		}

		if err := repository.LockBookForQueue(
			tx,
			bookID,
		); err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReservationNotFound
			}
			return err
		}

		reservation, err := repository.LockReservationByID(
			tx,
			reservationID,
		)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrReservationNotFound
			}
			return err
		}

		if reservation.BookID != bookID {
			return ErrReservationNotFound
		}

		if reservation.Status != "PENDING" {
			return ErrReservationNotActive
		}

		if err := repository.CancelReservation(
			tx,
			reservationID,
		); err != nil {
			return err
		}

		// Recalculate the pending queue after rejection.
		if err := repository.RecalculateQueuePositions(
			tx,
			bookID,
		); err != nil {
			return err
		}

		if err := notifyReservationDecision(
			tx,
			&reservation,
			false,
			rejectionReason,
		); err != nil {
			return err
		}

		return writeCirculationAudit(
			tx,
			staffID,
			"UPDATE",
			fmt.Sprintf(
				"Rejected reservation ID %d for user ID %d; reason: %s",
				reservation.ReservationID,
				reservation.UserID,
				rejectionReason,
			),
			ip,
			userAgent,
		)
	})
}

func FulfillReservation(
	db *gorm.DB,
	reservationID int64,
	staffID int,
	input FulfillReservationInput,
	ip string,
	userAgent string,
) (*BorrowResult, error) {
	if reservationID <= 0 || staffID <= 0 {
		return nil, ErrInvalidReservationRequest
	}

	dueDateText := strings.TrimSpace(input.DueDate)
	parsedDueDate, err := time.Parse("2006-01-02", dueDateText)
	if err != nil {
		return nil, ErrInvalidBorrowRequest
	}

	notes := strings.TrimSpace(input.BorrowNotes)
	var result BorrowResult

	err = db.Transaction(func(tx *gorm.DB) error {
		// Release any reservations whose pickup windows have expired.
		if err := expireReservationsTx(tx); err != nil {
			return err
		}

		reservation, err := repository.LockReservationByID(tx, reservationID)
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrReservationNotFound
		}
		if err != nil {
			return err
		}
		if reservation.Status != "NOTIFIED" || reservation.CopyID == nil {
			return ErrReservationNotActive
		}

		var copy model.BookCopy
		err = tx.Raw(`
			SELECT *
			FROM book_copy
			WHERE copy_id = ?
			FOR UPDATE
		`, *reservation.CopyID).Scan(&copy).Error
		if err != nil {
			return err
		}
		if copy.CopyID == 0 || copy.CopyStatus != "RESERVED" {
			return ErrCopyUnavailable
		}

		account, err := repository.GetBorrowerAccount(tx, reservation.UserID)
		if err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return ErrBorrowerNotEligible
			}
			return err
		}
		if account.StatusCode != "ACTIVE" ||
			(account.ExpirationDate != nil && !account.ExpirationDate.After(time.Now())) {
			return ErrBorrowerNotEligible
		}
		if account.RoleCode != "STUDENT" && account.RoleCode != "FACULTY" {
			return ErrBorrowerNotEligible
		}

		// Prevent borrowers from fulfilling reservations while they
		// have an overdue loan.
		var hasOverdueLoan bool

		if err := tx.Raw(`
	SELECT EXISTS (
		SELECT 1
		FROM loan AS l
		WHERE l.user_id = ?
		  AND l.status = 'OVERDUE'
		  AND l.due_date < CURRENT_DATE
	)
`, reservation.UserID).Scan(&hasOverdueLoan).Error; err != nil {
			return fmt.Errorf("check existing overdue loans: %w", err)
		}

		if hasOverdueLoan {
			return ErrActiveOverdueLoan
		}

		if err := enforceBorrowingLimit(
			tx,
			reservation.UserID,
			account.RoleCode,
		); err != nil {
			return err
		}

		loanDate, err := repository.GetDatabaseCurrentDate(tx)
		if err != nil {
			return err
		}
		loanDate = time.Date(
			loanDate.Year(), loanDate.Month(), loanDate.Day(),
			0, 0, 0, 0, time.UTC,
		)
		dueDate := time.Date(
			parsedDueDate.Year(), parsedDueDate.Month(), parsedDueDate.Day(),
			0, 0, 0, 0, time.UTC,
		)
		if dueDate.Before(loanDate) {
			return ErrInvalidBorrowRequest
		}

		loan := model.Loan{
			CopyID:       copy.CopyID,
			UserID:       reservation.UserID,
			LoanDate:     loanDate,
			DueDate:      dueDate,
			RenewalCount: 0,
			Status:       "BORROWED",
		}
		if notes != "" {
			loan.BorrowNotes = &notes
		}
		if err := repository.CreateLoan(tx, &loan); err != nil {
			return err
		}

		updated := tx.Model(&model.BookCopy{}).
			Where("copy_id = ? AND copy_status = 'RESERVED'", copy.CopyID).
			Update("copy_status", "BORROWED")
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return ErrCopyUnavailable
		}

		updated = tx.Model(&model.Reservation{}).
			Where("reservation_id = ? AND status = 'NOTIFIED'", reservationID).
			Updates(map[string]interface{}{
				"status":      "COMPLETED",
				"expiry_date": nil,
			})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return ErrReservationNotActive
		}

		barcode := ""
		if copy.Barcode != nil {
			barcode = *copy.Barcode
		}

		if err := writeCirculationAudit(
			tx,
			staffID,
			"CREATE",
			fmt.Sprintf(
				"Fulfilled reservation ID %d; created loan ID %d for user ID %d; copy ID %d",
				reservationID,
				loan.LoanID,
				reservation.UserID,
				copy.CopyID,
			),
			ip,
			userAgent,
		); err != nil {
			return err
		}

		result = BorrowResult{
			Loan:    loan,
			BookID:  copy.BookID,
			Barcode: barcode,
			Message: "Reservation fulfilled; book borrowed successfully",
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &result, nil
}

func notifyReservationDecision(
	tx *gorm.DB,
	reservation *model.Reservation,
	approved bool,
	rejectionReason string,
) error {
	user, err := repository.GetUserByID(tx, reservation.UserID)
	if err != nil {
		return fmt.Errorf("get reservation owner: %w", err)
	}

	if strings.TrimSpace(user.EmailAddress) == "" {
		return errors.New("reservation owner has no email address")
	}

	recipientName := "Library Borrower"

	profile, err := repository.GetUserProfileByUserID(
		tx,
		reservation.UserID,
	)

	if err == nil {
		nameParts := []string{
			profile.FirstName,
		}

		if profile.MiddleName != nil {
			nameParts = append(nameParts, *profile.MiddleName)
		}

		nameParts = append(nameParts, profile.LastName)

		if profile.SuffixExtension != nil {
			nameParts = append(nameParts, *profile.SuffixExtension)
		}

		var nonEmptyParts []string

		for _, part := range nameParts {
			if part = strings.TrimSpace(part); part != "" {
				nonEmptyParts = append(nonEmptyParts, part)
			}
		}

		if len(nonEmptyParts) > 0 {
			recipientName = strings.Join(nonEmptyParts, " ")
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return fmt.Errorf("retrieve reservation owner's profile: %w", err)
	}

	subject := "Reservation Rejected"
	message := "Your book reservation was rejected."
	status := "Rejected"

	if approved {
		subject = "Reservation Approved"
		message = "Your book reservation has been approved and is ready for pickup."
		status = "Approved"
	} else {
		rejectionReason = strings.TrimSpace(rejectionReason)

		if rejectionReason == "" {
			return errors.New("reservation rejection reason is required")
		}

		message += "\n\nReason: " + rejectionReason
	}

	referenceType := "RESERVATION"
	referenceID := reservation.ReservationID

	notification := model.Notification{
		UserID:        reservation.UserID,
		Type:          "RESERVATION",
		Channel:       repository.NotificationChannelInApp,
		Subject:       subject,
		Message:       message,
		IsRead:        false,
		ReferenceType: &referenceType,
		ReferenceID:   &referenceID,
	}

	if err := repository.CreateNotification(tx, &notification); err != nil {
		return fmt.Errorf("create reservation notification: %w", err)
	}

	emailDetails := []model.EmailOutboxDetail{
		{
			Label: "Reservation ID",
			Value: fmt.Sprintf("%d", reservation.ReservationID),
		},
		{
			Label: "Status",
			Value: status,
		},
	}

	if !approved {
		emailDetails = append(emailDetails, model.EmailOutboxDetail{
			Label: "Rejection Reason",
			Value: rejectionReason,
		})
	}

	details, err := json.Marshal(emailDetails)
	if err != nil {
		return fmt.Errorf("marshal reservation email details: %w", err)
	}

	email := model.EmailOutbox{
		RecipientEmail: user.EmailAddress,
		RecipientName:  recipientName,
		Subject:        "CARDex " + subject,
		Heading:        subject,
		Message:        message,
		Details:        details,
		Status:         "PENDING",
	}

	if err := repository.EnqueueEmail(tx, &email); err != nil {
		return fmt.Errorf("enqueue reservation email: %w", err)
	}

	return nil
}

// ProcessExpiredReservations automatically expires unclaimed reservations
// and releases their associated reserved copies.
func (s *NotificationService) ProcessExpiredReservations() error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		return expireReservationsTx(tx)
	})
}

// Call this from queue/fulfillment operations as well.
func ExpireReservations(db *gorm.DB) error {
	if db == nil {
		return errors.New("database connection is nil")
	}

	return db.Transaction(expireReservationsTx)
}

func expireReservationsTx(tx *gorm.DB) error {
	if tx == nil {
		return errors.New("transaction is nil")
	}

	return tx.Exec(`
		WITH expired AS (
			UPDATE reservation
			SET status = 'CANCELLED'
			WHERE reservation_id IN (
				SELECT reservation_id
				FROM reservation
				WHERE status = 'NOTIFIED'
				  AND expiry_date IS NOT NULL
				  AND expiry_date <= CURRENT_TIMESTAMP
				FOR UPDATE SKIP LOCKED
			)
			RETURNING copy_id
		)
		UPDATE book_copy AS c
		SET copy_status = 'AVAILABLE'
		FROM expired AS e
		WHERE c.copy_id = e.copy_id
		  AND c.copy_status = 'RESERVED'
		  AND e.copy_id IS NOT NULL
	`).Error
}
