// internal/repository/top_student_borrowers_repository.go

// internal/repository/top_student_borrowers_repository.go

package repository

import (
	"time"

	"gorm.io/gorm"
)

type TopStudentBorrowerRow struct {
	Rank                int       `json:"rank"`
	StudentName         string    `json:"student_name"`
	InstitutionalID     *string   `json:"institutional_id"`
	CourseProgram       *string   `json:"course_program"`
	TotalBooksBorrowed  int64     `json:"total_books_borrowed"`
	BooksReturnedOnTime int64     `json:"books_returned_on_time"`
	LateReturns         int64     `json:"late_returns"`
	LastBorrowDate      time.Time `json:"last_borrow_date"`
	OverdueCount        int64     `json:"overdue_count"`
	OverdueStatus       string    `json:"overdue_status"`
}

type TopStudentBorrowersResult struct {
	Students []TopStudentBorrowerRow `json:"students"`
}

func GetTopStudentBorrowers(
	db *gorm.DB,
	from time.Time,
	to time.Time,
) (TopStudentBorrowersResult, error) {

	result := TopStudentBorrowersResult{
		Students: make([]TopStudentBorrowerRow, 0),
	}

	if db == nil {
		return result, gorm.ErrInvalidDB
	}

	if from.After(to) {
		return result, gorm.ErrInvalidData
	}

	err := db.Raw(`
		WITH borrower_stats AS (
			SELECT
				u.user_id,

				COALESCE(
					NULLIF(
						BTRIM(
							CONCAT_WS(
								' ',
								up.first_name,
								up.middle_name,
								up.last_name,
								up.suffix_extension
							)
						),
						''
					),
					u.username
				) AS student_name,

				up.institutional_id,
				up.course::TEXT AS course_program,

				-- Borrowing statistics: selected reporting period only
				COUNT(l.loan_id)::BIGINT AS total_books_borrowed,

				COUNT(l.loan_id) FILTER (
					WHERE l.return_date IS NOT NULL
					  AND l.return_date <= l.due_date
				)::BIGINT AS books_returned_on_time,

				MAX(l.loan_date) AS last_borrow_date,

				-- Historical late returns: ALL borrowing history
				(
					SELECT COUNT(*)
					FROM loan hl
					WHERE hl.user_id = u.user_id
					  AND hl.return_date IS NOT NULL
					  AND hl.return_date > hl.due_date
				)::BIGINT AS late_returns,

				-- Currently outstanding overdue loans: ALL history
				(
					SELECT COUNT(*)
					FROM loan ol
					WHERE ol.user_id = u.user_id
					  AND ol.return_date IS NULL
					  AND ol.due_date < CURRENT_DATE
				)::BIGINT AS overdue_count

			FROM "user" u

			INNER JOIN user_profile up
				ON up.user_id = u.user_id

			INNER JOIN loan l
				ON l.user_id = u.user_id

			WHERE u.role_id = 5
			  AND l.loan_date BETWEEN ? AND ?

			GROUP BY
				u.user_id,
				u.username,
				up.first_name,
				up.middle_name,
				up.last_name,
				up.suffix_extension,
				up.institutional_id,
				up.course

			HAVING COUNT(l.loan_id) > 0
		),

		eligible_students AS (
			SELECT
				ROW_NUMBER() OVER (
					ORDER BY
						bs.total_books_borrowed DESC,
						bs.student_name ASC,
						bs.user_id ASC
				)::INT AS rank,

				bs.*

			FROM borrower_stats bs

			-- Eligibility uses the student's entire borrowing history
			WHERE bs.late_returns = 0
			  AND bs.overdue_count = 0
		)

		SELECT
			es.rank,
			es.student_name,
			es.institutional_id,
			es.course_program,
			es.total_books_borrowed,
			es.books_returned_on_time,
			es.late_returns,
			es.last_borrow_date,
			es.overdue_count,

			CASE
				WHEN es.overdue_count = 0
					THEN '0 — Clean'
				ELSE
					es.overdue_count::TEXT || ' — Overdue'
			END AS overdue_status

		FROM eligible_students es

		WHERE es.rank <= 10

		ORDER BY es.rank ASC

	`, from, to).Scan(&result.Students).Error

	if err != nil {
		return result, err
	}

	return result, nil
}
