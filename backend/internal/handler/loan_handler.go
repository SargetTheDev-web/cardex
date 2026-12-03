// internal/handler/loan_handler.go

// internal/handler/loan_handler.go

package handler

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"backend/internal/service"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// =====================================================
// BORROW BOOK
// =====================================================

type borrowBookRequest struct {
	UserID  int    `json:"user_id" binding:"required,gt=0"`
	Barcode string `json:"barcode" binding:"required"`
	BookID  int    `json:"book_id" binding:"required,gt=0"`
	DueDate string `json:"due_date" binding:"required"`
	Notes   string `json:"notes"`
}

func BorrowBookHandler(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req borrowBookRequest

		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"status":  http.StatusBadRequest,
				"error":   "invalid_request",
				"message": "A valid user_id, barcode, book_id, and due_date are required.",
			})
			return
		}

		req.Barcode = strings.TrimSpace(req.Barcode)
		req.DueDate = strings.TrimSpace(req.DueDate)
		req.Notes = strings.TrimSpace(req.Notes)

		if req.Barcode == "" || req.DueDate == "" {
			c.JSON(http.StatusBadRequest, gin.H{
				"status":  http.StatusBadRequest,
				"error":   "invalid_request",
				"message": "Barcode and due_date are required.",
			})
			return
		}

		staffID := c.GetInt("user_id")
		if staffID <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{
				"status": http.StatusUnauthorized,
				"error":  "unauthorized",
			})
			return
		}

		result, err := service.BorrowBook(
			db,
			req.UserID,
			req.Barcode,
			req.BookID,
			req.DueDate,
			req.Notes,
			staffID,
			c.ClientIP(),
			c.Request.UserAgent(),
		)

		if err != nil {
			log.Printf("BorrowBook failed: %v", err)

			switch {
			case errors.Is(err, service.ErrInvalidBorrowRequest):
				c.JSON(http.StatusBadRequest, gin.H{
					"status":  http.StatusBadRequest,
					"error":   "invalid_request",
					"message": err.Error(),
				})

			case errors.Is(err, service.ErrBorrowerNotEligible):
				c.JSON(http.StatusForbidden, gin.H{
					"status":  http.StatusForbidden,
					"error":   "borrower_not_eligible",
					"message": "The borrower account is not eligible to borrow.",
				})

			case errors.Is(err, service.ErrCopyUnavailable):
				c.JSON(http.StatusConflict, gin.H{
					"status":  http.StatusConflict,
					"error":   "copy_unavailable",
					"message": "The copy does not exist or is not available.",
				})

			case errors.Is(err, service.ErrInvalidLoanPolicy):
				c.JSON(http.StatusInternalServerError, gin.H{
					"status":  http.StatusInternalServerError,
					"error":   "invalid_loan_policy",
					"message": "The borrowing policy is missing or invalid.",
				})

			case errors.Is(err, service.ErrActiveOverdueLoan):
				c.JSON(http.StatusConflict, gin.H{
					"status":  http.StatusConflict,
					"error":   "active_overdue_loan",
					"message": err.Error(),
				})

			case errors.Is(err, service.ErrBorrowingLimitReached):
				c.JSON(http.StatusConflict, gin.H{
					"status":  http.StatusConflict,
					"error":   "borrowing_limit_reached",
					"message": err.Error(),
				})

			default:
				c.JSON(http.StatusInternalServerError, gin.H{
					"status":  http.StatusInternalServerError,
					"error":   "borrow_failed",
					"message": "Unable to process the borrowing transaction.",
				})
			}
			return
		}

		c.JSON(http.StatusCreated, gin.H{
			"status":  http.StatusCreated,
			"message": result.Message,
			"data":    result,
		})
	}
}

// =====================================================
// RETURN BOOK
// =====================================================

type returnBookRequest struct {
	LoanID    int64   `json:"loan_id" binding:"required,gt=0"`
	Amount    float64 `json:"amount" binding:"gte=0"`
	Condition string  `json:"condition" binding:"required"`
	Notes     string  `json:"notes"`
}

func ReturnBookHandler(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		var req returnBookRequest

		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"status":  http.StatusBadRequest,
				"error":   "invalid_request",
				"message": "A valid loan_id, amount, and condition are required.",
			})
			return
		}

		// Normalize user input before validation.
		req.Condition = strings.ToUpper(strings.TrimSpace(req.Condition))
		req.Notes = strings.TrimSpace(req.Notes)

		if req.LoanID <= 0 ||
			req.Amount < 0 ||
			req.Condition != "GOOD" &&
				req.Condition != "DAMAGED" &&
				req.Condition != "LOST" {
			c.JSON(http.StatusBadRequest, gin.H{
				"status":  http.StatusBadRequest,
				"error":   "invalid_return_request",
				"message": "A valid loan_id and condition (GOOD, DAMAGED, or LOST) are required.",
			})
			return
		}

		staffID := c.GetInt("user_id")
		if staffID <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{
				"status": http.StatusUnauthorized,
				"error":  "unauthorized",
			})
			return
		}

		result, err := service.ReturnBook(
			db,
			req.LoanID,
			req.Condition,
			req.Notes,
			req.Amount,
			staffID,
			c.ClientIP(),
			c.Request.UserAgent(),
		)

		if err != nil {
			log.Printf(
				"[BOOK RETURN] staff_id=%d loan_id=%d condition=%s error=%v",
				staffID,
				req.LoanID,
				req.Condition,
				err,
			)

			switch {
			case errors.Is(err, service.ErrInvalidReturnRequest):
				c.JSON(http.StatusBadRequest, gin.H{
					"status":  http.StatusBadRequest,
					"error":   "invalid_request",
					"message": "A valid loan ID, non-negative fine amount, and condition are required.",
				})

			case errors.Is(err, service.ErrLoanNotFound):
				c.JSON(http.StatusConflict, gin.H{
					"status":  http.StatusConflict,
					"error":   "active_loan_not_found",
					"message": "No active loan was found for this loan ID.",
				})

			case errors.Is(err, service.ErrInvalidFinePolicy):
				c.JSON(http.StatusInternalServerError, gin.H{
					"status":  http.StatusInternalServerError,
					"error":   "invalid_fine_policy",
					"message": "The fine policy is missing or invalid.",
				})

			default:
				c.JSON(http.StatusInternalServerError, gin.H{
					"status":  http.StatusInternalServerError,
					"error":   "return_failed",
					"message": "Unable to process the book return transaction.",
				})
			}
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"status":  http.StatusOK,
			"message": result.Message,
			"data":    result,
		})
	}
}

// =====================================================
// RECENT TRANSACTIONS
// =====================================================

func GetRecentTransactionsHandler(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		transactions, err := service.GetRecentTransactions(db)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{
				"status":  http.StatusInternalServerError,
				"error":   "transactions_fetch_failed",
				"message": "Unable to retrieve recent transactions.",
			})
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"status": http.StatusOK,
			"data":   transactions,
		})
	}
}

// =====================================================
// MY LOANS
// =====================================================

func GetMyLoansHandler(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetInt("user_id")

		if userID <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{
				"status":  http.StatusUnauthorized,
				"error":   "UNAUTHORIZED",
				"message": "Authentication required.",
			})
			return
		}

		loans, err := service.GetMyLoans(db, userID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{
				"status":  http.StatusInternalServerError,
				"error":   "LOAN_RETRIEVAL_FAILED",
				"message": "Unable to retrieve your loans.",
			})
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"status":  http.StatusOK,
			"error":   nil,
			"message": "Loans retrieved successfully.",
			"data":    loans,
		})
	}
}

// =====================================================
// BORROWER LOAN RENEWAL
// =====================================================

func RenewMyLoanHandler(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		userID := c.GetInt("user_id")

		if userID <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{
				"status":  http.StatusUnauthorized,
				"error":   "UNAUTHORIZED",
				"message": "Authentication required.",
			})
			return
		}

		loanID, err := strconv.ParseInt(c.Param("loan_id"), 10, 64)
		if err != nil || loanID <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{
				"status":  http.StatusBadRequest,
				"error":   "INVALID_LOAN_ID",
				"message": "A valid loan ID is required.",
			})
			return
		}

		result, err := service.RenewMyLoan(
			db,
			loanID,
			userID,
			c.ClientIP(),
			c.Request.UserAgent(),
		)

		if err != nil {
			log.Printf(
				"[BORROWER LOAN RENEWAL] user_id=%d loan_id=%d error=%v",
				userID,
				loanID,
				err,
			)

			handleLoanRenewalError(c, err)
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"status":  http.StatusOK,
			"error":   nil,
			"message": result.Message,
			"data":    result,
		})
	}
}

// =====================================================
// STAFF LOAN RENEWAL
// =====================================================

func RenewLoanHandler(db *gorm.DB) gin.HandlerFunc {
	return func(c *gin.Context) {
		staffID := c.GetInt("user_id")

		if staffID <= 0 {
			c.JSON(http.StatusUnauthorized, gin.H{
				"status":  http.StatusUnauthorized,
				"error":   "UNAUTHORIZED",
				"message": "Authentication required.",
			})
			return
		}

		loanID, err := strconv.ParseInt(c.Param("loan_id"), 10, 64)
		if err != nil || loanID <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{
				"status":  http.StatusBadRequest,
				"error":   "INVALID_LOAN_ID",
				"message": "A valid loan ID is required.",
			})
			return
		}

		result, err := service.RenewLoan(
			db,
			loanID,
			staffID,
			c.ClientIP(),
			c.Request.UserAgent(),
		)

		if err != nil {
			log.Printf(
				"[STAFF LOAN RENEWAL] staff_id=%d loan_id=%d error=%v",
				staffID,
				loanID,
				err,
			)

			handleLoanRenewalError(c, err)
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"status":  http.StatusOK,
			"error":   nil,
			"message": result.Message,
			"data":    result,
		})
	}
}

// =====================================================
// LOAN RENEWAL ERROR HANDLING
// =====================================================

func handleLoanRenewalError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrLoanNotFound):
		c.JSON(http.StatusNotFound, gin.H{
			"status":  http.StatusNotFound,
			"error":   "LOAN_NOT_FOUND",
			"message": "Loan not found.",
		})

	case errors.Is(err, service.ErrInvalidLoanRequest):
		c.JSON(http.StatusBadRequest, gin.H{
			"status":  http.StatusBadRequest,
			"error":   "INVALID_LOAN_REQUEST",
			"message": "Invalid loan request.",
		})

	case errors.Is(err, service.ErrRenewalNotAllowed):
		c.JSON(http.StatusConflict, gin.H{
			"status":  http.StatusConflict,
			"error":   "RENEWAL_NOT_ALLOWED",
			"message": "This loan is not eligible for renewal.",
		})

	case errors.Is(err, service.ErrMaxRenewalsReached):
		c.JSON(http.StatusConflict, gin.H{
			"status":  http.StatusConflict,
			"error":   "MAX_RENEWALS_REACHED",
			"message": "The maximum number of renewals has been reached.",
		})

	case errors.Is(err, service.ErrUnpaidFineExists):
		c.JSON(http.StatusConflict, gin.H{
			"status":  http.StatusConflict,
			"error":   "UNPAID_FINE_EXISTS",
			"message": "Outstanding fines must be settled before renewing this loan.",
		})

	case errors.Is(err, service.ErrPendingReservation):
		c.JSON(http.StatusConflict, gin.H{
			"status":  http.StatusConflict,
			"error":   "PENDING_RESERVATION_EXISTS",
			"message": "Another borrower has reserved this book. Renewal is not allowed.",
		})

	default:
		c.JSON(http.StatusInternalServerError, gin.H{
			"status":  http.StatusInternalServerError,
			"error":   "LOAN_RENEWAL_FAILED",
			"message": "Unable to renew this loan.",
		})
	}
}
