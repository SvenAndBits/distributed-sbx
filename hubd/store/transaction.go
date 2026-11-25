package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

// Every store write runs through writeValue, write or exec, and every read
// that needs one snapshot across statements through readValue or read. See
// docs/idl/0088-run-hubd-writes-as-serializable-transactions-with-retry.md.
const (
	// slowTransactionThreshold is how long a write may wait for the writer
	// connection, and how long its transaction may run, before the helper logs
	// a warning naming its operation.
	slowTransactionThreshold = time.Second
	// maxWriteAttempts bounds how often a write body runs after retryable
	// failures before the helper returns the last failure.
	maxWriteAttempts = 5
)

// transactionConfig holds what tests change about the transaction helpers. It
// is fixed when the store opens (openWithTransactions), before any goroutine of
// the store can reach the helpers, and never changes afterwards.
type transactionConfig struct {
	// clock measures how long a write transaction runs. It is separate from
	// Store.now, which tests freeze.
	clock  func() time.Time
	logger *slog.Logger
	// retryable reports whether a failed attempt runs the body again.
	retryable func(error) bool
	// repeat runs every write body twice and rolls the first run back, so that
	// tests find bodies that cannot run more than once. Test only.
	repeat bool
}

func defaultTransactionConfig() transactionConfig {
	return transactionConfig{clock: time.Now, logger: slog.Default(), retryable: isRetryable}
}

// isRetryable reports whether a write failed only because a concurrent
// transaction conflicted with it. SQLite has one writer connection, so no
// write conflicts and none is retried.
func isRetryable(error) bool { return false }

// writeValue runs body in a write transaction and commits it. body may run
// more than once: after a retryable failure, and twice per attempt while
// transactionConfig.repeat is set. Go state that body fills is reset at the
// start of body; effects outside the database follow the rules in IDL 0088.
// operation names the exported Store method in logs and in the errors of the
// transaction itself; body errors are returned unchanged.
func writeValue[T any](ctx context.Context, s *Store, operation string, body func(*sql.Tx) (T, error)) (T, error) {
	return writeOn(ctx, s.writer, s.transactions, operation, body)
}

// write is writeValue for a body that returns no value.
func (s *Store) write(ctx context.Context, operation string, body func(*sql.Tx) error) error {
	_, err := writeValue(ctx, s, operation, noValue(body))
	return err
}

// exec runs one write statement in its own write transaction.
func (s *Store) exec(ctx context.Context, operation, query string, args ...any) (sql.Result, error) {
	return execOn(ctx, s.writer, s.transactions, operation, query, args...)
}

// execOn is exec on a database the caller opened, for the package functions
// the doctor calls on its own connection.
func execOn(ctx context.Context, db *sql.DB, config transactionConfig, operation, query string, args ...any) (sql.Result, error) {
	return writeOn(ctx, db, config, operation, func(tx *sql.Tx) (sql.Result, error) {
		return tx.ExecContext(ctx, query, args...) //nolint:wrapcheck // Callers wrap statement errors as they did before.
	})
}

func noValue(body func(*sql.Tx) error) func(*sql.Tx) (struct{}, error) {
	return func(tx *sql.Tx) (struct{}, error) { return struct{}{}, body(tx) }
}

// writeOn runs the attempts of one write. A committed attempt is never run
// again, even when releasing its connection afterwards fails.
func writeOn[T any](
	ctx context.Context, db *sql.DB, config transactionConfig, operation string, body func(*sql.Tx) (T, error),
) (T, error) {
	var zero T
	var err error
	for attempt := 1; attempt <= maxWriteAttempts; attempt++ {
		var value T
		var own, committed bool
		err = nil
		if config.repeat {
			// Test only: the first run is rolled back unconditionally.
			_, _, own, err = runWrite(ctx, db, config, operation, body, false)
		}
		if err == nil {
			value, committed, own, err = runWrite(ctx, db, config, operation, body, true)
		}
		if err == nil {
			return value, nil
		}
		if committed || !config.retryable(err) {
			if own {
				return zero, fmt.Errorf("%s: %w", operation, err)
			}
			return zero, err
		}
	}
	return zero, fmt.Errorf("%s: failed after %d attempts: %w", operation, maxWriteAttempts, err)
}

// runWrite runs body once in its own transaction and commits it, or rolls it
// back when commit is false. A body error or a panic rolls back. own reports
// that err includes a failure of the helper's own steps; writeOn names the
// operation in those. A wait for the writer connection longer than
// slowTransactionThreshold is logged, and so is a transaction held longer; the
// hold is measured from begin, so the wait is not counted in it.
func runWrite[T any](
	ctx context.Context, db *sql.DB, config transactionConfig, operation string, body func(*sql.Tx) (T, error), commit bool,
) (value T, committed, own bool, resultErr error) {
	waitStart := config.clock()
	conn, err := db.Conn(ctx)
	// Logged for a canceled wait too: the caller waited that long.
	if waited := config.clock().Sub(waitStart); waited > slowTransactionThreshold {
		config.logger.Warn(fmt.Sprintf("waited %s for the database writer", waited), "operation", operation, "duration", waited)
	}
	if err != nil {
		return value, false, true, fmt.Errorf("acquire the database writer: %w", err)
	}
	defer func() {
		if err := conn.Close(); err != nil && !errors.Is(err, sql.ErrConnDone) {
			own, resultErr = true, errors.Join(resultErr, fmt.Errorf("release the database writer: %w", err))
		}
	}()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return value, false, true, fmt.Errorf("begin write transaction: %w", err)
	}
	start := config.clock()
	defer func() {
		// Runs on a panic too, so the writer connection is never left in a transaction.
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			own, resultErr = true, errors.Join(resultErr, fmt.Errorf("roll back write transaction: %w", err))
		}
		if elapsed := config.clock().Sub(start); elapsed > slowTransactionThreshold {
			config.logger.Warn(fmt.Sprintf("write transaction held for %s", elapsed), "operation", operation, "duration", elapsed)
		}
	}()
	value, err = body(tx)
	if err != nil {
		return value, false, false, err
	}
	if !commit {
		return value, false, false, nil
	}
	if err := tx.Commit(); err != nil {
		return value, false, true, fmt.Errorf("commit write transaction: %w", err)
	}
	return value, true, false, nil
}

// readValue runs body in a read-only transaction on the operational readers,
// so that every statement in it reads one snapshot. It runs body once.
func readValue[T any](ctx context.Context, s *Store, operation string, body func(*sql.Tx) (T, error)) (T, error) {
	return readValueOn(ctx, s.readers, operation, body)
}

func readValueOn[T any](ctx context.Context, pool *sql.DB, operation string, body func(*sql.Tx) (T, error)) (value T, resultErr error) {
	tx, err := pool.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return value, fmt.Errorf("%s: begin read transaction: %w", operation, err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			resultErr = errors.Join(resultErr, fmt.Errorf("%s: roll back read transaction: %w", operation, err))
		}
	}()
	value, err = body(tx)
	if err != nil {
		return value, err
	}
	if err := tx.Commit(); err != nil {
		return value, fmt.Errorf("%s: end read transaction: %w", operation, err)
	}
	return value, nil
}

// read is readValue for a body that returns no value.
func (s *Store) read(ctx context.Context, operation string, body func(*sql.Tx) error) error {
	_, err := readValue(ctx, s, operation, func(tx *sql.Tx) (struct{}, error) { return struct{}{}, body(tx) })
	return err
}
