package services

import (
	"context"
	"database/sql"
	"errors"
	"math/rand/v2"
	"time"

	driver "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
)

const businessTransactionTimeout = 8 * time.Second
const businessTransactionAttempts = 3

var errTransactionBusy = errors.New("transaction_busy")

// A callback may only perform transactional SQL work; no external calls,
// notifications or irreversible side effects. Each attempt owns a fresh
// transaction. Never retry a failed COMMIT: its outcome may be ambiguous.
func businessAttempt(db *gorm.DB, fn func(*gorm.DB) error) (error, bool) {
	tx := db.Begin(&sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if tx.Error != nil {
		return tx.Error, false
	}
	defer tx.Rollback() // also covers panic; harmless after commit/rollback
	if err := fn(tx); err != nil {
		rollbackErr := tx.Rollback().Error
		var sqlErr *driver.MySQLError
		if errors.As(err, &sqlErr) {
			// 1213 means InnoDB aborted the transaction. 1205 may only
			// abort a statement, so require explicit successful rollback.
			if sqlErr.Number == 1213 || (sqlErr.Number == 1205 && rollbackErr == nil) {
				return err, true
			}
		}
		return err, false
	}
	return tx.Commit().Error, false
}

// One shared deadline includes lock waits, rollback, all attempts and backoff.
// READ COMMITTED avoids ordinary repeatable-read gap locks; callers still lock
// all mutable rows and revalidate business preconditions before writing.
func businessTransaction(db *gorm.DB, fn func(*gorm.DB) error) error {
	if db == nil {
		return errors.New("transaction_unavailable")
	}
	ctx, cancel := context.WithTimeout(db.Statement.Context, businessTransactionTimeout)
	defer cancel()
	return runBusinessRetries(ctx, func() (error, bool) {
		return businessAttempt(db.WithContext(ctx), fn)
	})
}

func runBusinessRetries(ctx context.Context, attempt func() (error, bool)) error {
	for i := 0; i < businessTransactionAttempts; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err, retry := attempt()
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !retry {
			return err
		}
		if i+1 == businessTransactionAttempts {
			return errTransactionBusy
		}
		delay := time.Duration((20+rand.IntN(31))*(1<<i)) * time.Millisecond
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	return errTransactionBusy
}
