package repository

import (
	"time"

	"gorm.io/gorm"
)

type TopStudentBorrowerRow struct {
	Rank                *int      `json:"rank"`
	StudentName         string    `json:"student_name"`
	InstitutionalID     *string   `json:"institutional_id"`
	CourseProgram       *string   `json:"course_program"`
	TotalBooksBorrowed  int64     `json:"total_books_borrowed"`
	BooksReturnedOnTime int64     `json:"books_returned_on_time"`
	LastBorrowDate      time.Time `json:"last_borrow_date"`
	OverdueCount        int64     `json:"overdue_count"`
	OverdueStatus       string    `json:"overdue_status"`
}

type TopStudentBorrowersResult struct {
	Students        []TopStudentBorrowerRow `json:"students"`
	OverdueStudents []TopStudentBorrowerRow `json:"overdue_students"`
}

func GetTopStudentBorrowers(
	db *gorm.DB,
	from time.Time,
	to time.Time,
) (TopStudentBorrowersResult, error) {

	result := TopStudentBorrowersResult{
		Students:        make([]TopStudentBorrowerRow, 0),
		OverdueStudents: make([]TopStudentBorrowerRow, 0),
	}

	var rows []struct {
		TopStudentBorrowerRow
		IsEligible bool `gorm:"column:is_eligible"`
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

				COUNT(l.loan_id)::BIGINT AS total_books_borrowed,

				COUNT(l.loan_id) FILTER (
					WHERE l.return_date IS NOT NULL
					  AND l.return_date <= l.due_date
				)::BIGINT AS books_returned_on_time,

				MAX(l.loan_date) AS last_borrow_date,

				COUNT(l.loan_id) FILTER (
					WHERE
						(
							l.return_date IS NOT NULL
							AND l.return_date > l.due_date
						)
						OR
						(
							l.return_date IS NULL
							AND l.due_date < CURRENT_DATE
						)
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
			WHERE bs.overdue_count = 0
		),

		overdue_students AS (
			SELECT
				bs.*,

				ROW_NUMBER() OVER (
					ORDER BY
						bs.total_books_borrowed DESC,
						bs.student_name ASC,
						bs.user_id ASC
				)::INT AS display_order

			FROM borrower_stats bs
			WHERE bs.overdue_count > 0
		),

		combined_results AS (

			-- Eligible Top 10
			SELECT
				es.rank,
				es.student_name,
				es.institutional_id,
				es.course_program,
				es.total_books_borrowed,
				es.books_returned_on_time,
				es.last_borrow_date,
				es.overdue_count,
				TRUE AS is_eligible

			FROM eligible_students es
			WHERE es.rank <= 10

			UNION ALL

			-- Students excluded due to overdue records
			SELECT
				NULL::INT AS rank,
				os.student_name,
				os.institutional_id,
				os.course_program,
				os.total_books_borrowed,
				os.books_returned_on_time,
				os.last_borrow_date,
				os.overdue_count,
				FALSE AS is_eligible

			FROM overdue_students os
			WHERE os.display_order <= 10
		)

		SELECT
			cr.rank,
			cr.student_name,
			cr.institutional_id,
			cr.course_program,
			cr.total_books_borrowed,
			cr.books_returned_on_time,
			cr.last_borrow_date,
			cr.overdue_count,

			CASE
				WHEN cr.overdue_count = 0
					THEN '0 — Clean'
				ELSE
					cr.overdue_count::TEXT || ' — Overdue'
			END AS overdue_status,

			cr.is_eligible

		FROM combined_results cr

		ORDER BY
			cr.is_eligible DESC,
			cr.rank ASC NULLS LAST,
			cr.total_books_borrowed DESC
	`, from, to).Scan(&rows).Error

	if err != nil {
		return result, err
	}

	for _, row := range rows {
		if row.IsEligible {
			result.Students = append(
				result.Students,
				row.TopStudentBorrowerRow,
			)
		} else {
			result.OverdueStudents = append(
				result.OverdueStudents,
				row.TopStudentBorrowerRow,
			)
		}
	}

	return result, nil
}
