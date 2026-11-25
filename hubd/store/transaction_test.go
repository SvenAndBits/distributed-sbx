package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const probeOperation = "ProbeOperation"

var errProbeConflict = errors.New("probe conflict")

// transactionFixture opens a store on a real file with a probe table. The
// run-twice switch is off unless change turns it on, so each test states the
// mode it checks.
func transactionFixture(t *testing.T, change func(*transactionConfig)) *Store {
	t.Helper()
	config := defaultTransactionConfig()
	if change != nil {
		change(&config)
	}
	s := openWith(t, freshDatabase(t), config)
	if _, err := s.writer.ExecContext(t.Context(), "CREATE TABLE helper_probe (id INTEGER PRIMARY KEY, value TEXT NOT NULL)"); err != nil {
		t.Fatalf("create probe table: %v", err)
	}
	return s
}

func insertProbe(ctx context.Context, tx *sql.Tx, id int, value string) error {
	if _, err := tx.ExecContext(ctx, "INSERT INTO helper_probe (id, value) VALUES (?, ?)", id, value); err != nil {
		return fmt.Errorf("insert probe %d: %w", id, err)
	}
	return nil
}

func probeValues(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.readers.QueryContext(t.Context(), "SELECT value FROM helper_probe ORDER BY id")
	if err != nil {
		t.Fatalf("list probes: %v", err)
	}
	defer func() { _ = rows.Close() }()
	values := []string{}
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			t.Fatalf("scan probe: %v", err)
		}
		values = append(values, value)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list probes: %v", err)
	}
	return values
}

func TestWriteHelpersCommit(t *testing.T) {
	t.Parallel()
	s := transactionFixture(t, nil)
	ctx := t.Context()

	if err := s.write(ctx, probeOperation, func(tx *sql.Tx) error { return insertProbe(ctx, tx, 1, "write") }); err != nil {
		t.Fatalf("write: %v", err)
	}
	id, err := writeValue(ctx, s, probeOperation, func(tx *sql.Tx) (int64, error) {
		var id int64
		err := tx.QueryRowContext(ctx, "INSERT INTO helper_probe (id, value) VALUES (2, 'value') RETURNING id").Scan(&id)
		return id, err
	})
	if err != nil || id != 2 {
		t.Fatalf("writeValue = %d, %v; want 2, nil", id, err)
	}
	result, err := s.exec(ctx, probeOperation, "INSERT INTO helper_probe (id, value) VALUES (?, ?)", 3, "exec")
	if err != nil {
		t.Fatalf("exec: %v", err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("exec affected %d rows, %v; want 1", n, err)
	}
	if got := strings.Join(probeValues(t, s), ","); got != "write,value,exec" {
		t.Fatalf("committed probes = %q, want write,value,exec", got)
	}
}

func TestWriteRollsBackOnError(t *testing.T) {
	t.Parallel()
	s := transactionFixture(t, nil)
	ctx := t.Context()

	err := s.write(ctx, probeOperation, func(tx *sql.Tx) error {
		if err := insertProbe(ctx, tx, 1, "rolled back"); err != nil {
			return err
		}
		return errProbeConflict
	})
	if !errors.Is(err, errProbeConflict) {
		t.Fatalf("write = %v, want the body's error", err)
	}
	// A real constraint failure runs once and comes back as the driver's error.
	runs := 0
	err = s.write(ctx, probeOperation, func(tx *sql.Tx) error {
		runs++
		_, err := tx.ExecContext(ctx, "INSERT INTO helper_probe (id, value) VALUES (1, NULL)")
		return err //nolint:wrapcheck // The test checks the driver's error as the body returns it.
	})
	if err == nil || !strings.Contains(err.Error(), "NOT NULL constraint failed") || strings.Contains(err.Error(), probeOperation) {
		t.Fatalf("write of a NOT NULL violation = %v, want the driver's constraint error unchanged", err)
	}
	if runs != 1 {
		t.Fatalf("body with a constraint failure ran %d times, want 1", runs)
	}
	if got := probeValues(t, s); len(got) != 0 {
		t.Fatalf("probes after failed writes = %q, want none", got)
	}
}

func TestWriteRollsBackOnPanic(t *testing.T) {
	t.Parallel()
	s := transactionFixture(t, nil)
	ctx := t.Context()

	func() {
		defer func() {
			if recovered := recover(); recovered != "probe panic" {
				t.Fatalf("recovered %v, want the body's panic", recovered)
			}
		}()
		_ = s.write(ctx, probeOperation, func(tx *sql.Tx) error {
			if err := insertProbe(ctx, tx, 1, "rolled back"); err != nil {
				return err
			}
			panic("probe panic")
		})
	}()

	// The writer is one connection: a transaction left open by the panic would
	// block this write until the deadline.
	deadline, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.write(deadline, probeOperation, func(tx *sql.Tx) error { return insertProbe(deadline, tx, 2, "after") }); err != nil {
		t.Fatalf("write after a panic: %v", err)
	}
	if got := strings.Join(probeValues(t, s), ","); got != "after" {
		t.Fatalf("probes = %q, want only the write after the panic", got)
	}
}

func TestWriteRetriesARetryableFailure(t *testing.T) {
	t.Parallel()
	s := transactionFixture(t, func(c *transactionConfig) {
		c.retryable = func(err error) bool { return errors.Is(err, errProbeConflict) }
	})
	ctx := t.Context()

	runs := 0
	err := s.write(ctx, probeOperation, func(tx *sql.Tx) error {
		runs++
		if err := insertProbe(ctx, tx, 1, fmt.Sprintf("run %d", runs)); err != nil {
			return err
		}
		if runs == 1 {
			return errProbeConflict
		}
		return nil
	})
	if err != nil {
		t.Fatalf("write = %v, want success on the second attempt", err)
	}
	if runs != 2 {
		t.Fatalf("body ran %d times, want 2", runs)
	}
	if got := strings.Join(probeValues(t, s), ","); got != "run 2" {
		t.Fatalf("probes = %q, want only the second attempt's row", got)
	}
}

func TestWriteRetriesAreBounded(t *testing.T) {
	t.Parallel()
	s := transactionFixture(t, func(c *transactionConfig) {
		c.retryable = func(err error) bool { return errors.Is(err, errProbeConflict) }
	})
	ctx := t.Context()

	runs := 0
	err := s.write(ctx, probeOperation, func(*sql.Tx) error { runs++; return errProbeConflict })
	if !errors.Is(err, errProbeConflict) {
		t.Fatalf("write = %v, want the last attempt's error", err)
	}
	want := fmt.Sprintf("%s: failed after %d attempts", probeOperation, maxWriteAttempts)
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("write error %q does not contain %q", err, want)
	}
	if runs != maxWriteAttempts {
		t.Fatalf("body ran %d times, want %d", runs, maxWriteAttempts)
	}
}

func TestWriteWarnsWhenATransactionIsSlow(t *testing.T) {
	t.Parallel()
	var nanos atomic.Int64
	var output bytes.Buffer
	s := transactionFixture(t, func(c *transactionConfig) {
		c.clock = func() time.Time { return time.Unix(0, nanos.Load()) }
		c.logger = slog.New(slog.NewTextHandler(&output, nil))
	})
	ctx := t.Context()

	if err := s.write(ctx, "FastOperation", func(tx *sql.Tx) error {
		nanos.Add(int64(slowTransactionThreshold))
		return insertProbe(ctx, tx, 1, "fast")
	}); err != nil {
		t.Fatalf("fast write: %v", err)
	}
	if output.Len() != 0 {
		t.Fatalf("a transaction at the threshold logged %q, want nothing", output.String())
	}
	if err := s.write(ctx, probeOperation, func(tx *sql.Tx) error {
		nanos.Add(int64(slowTransactionThreshold + time.Millisecond))
		return insertProbe(ctx, tx, 2, "slow")
	}); err != nil {
		t.Fatalf("slow write: %v", err)
	}
	logged := output.String()
	for _, want := range []string{"level=WARN", `msg="write transaction held for 1.001s"`, "operation=" + probeOperation} {
		if !strings.Contains(logged, want) {
			t.Fatalf("slow write logged %q, want %q", logged, want)
		}
	}
}

func TestRepeatRunsEveryWriteBodyTwice(t *testing.T) {
	t.Parallel()
	s := transactionFixture(t, func(c *transactionConfig) { c.repeat = true })
	ctx := t.Context()

	runs := 0
	// The fixed key fails the second run unless the first was rolled back.
	if err := s.write(ctx, probeOperation, func(tx *sql.Tx) error { runs++; return insertProbe(ctx, tx, 1, "write") }); err != nil {
		t.Fatalf("write: %v", err)
	}
	if runs != 2 {
		t.Fatalf("body ran %d times, want 2", runs)
	}
	if _, err := s.exec(ctx, probeOperation, "INSERT INTO helper_probe (id, value) VALUES (2, 'exec')"); err != nil {
		t.Fatalf("exec: %v", err)
	}
	if got := strings.Join(probeValues(t, s), ","); got != "write,exec" {
		t.Fatalf("probes = %q, want one row per write", got)
	}

	// A body that is not safe to repeat fails in this mode.
	appended := []int{}
	err := s.write(ctx, probeOperation, func(tx *sql.Tx) error {
		appended = append(appended, 3)
		if len(appended) > 1 {
			return errors.New("body state was not reset")
		}
		return insertProbe(ctx, tx, 3, "unsafe")
	})
	if err == nil {
		t.Fatal("write of a body that keeps state between runs succeeded, want its error")
	}
}

// modernc's SQLite driver ignores sql.TxOptions.ReadOnly, so on SQLite the
// write is refused by the operational readers' query_only connection, not by
// the helper's transaction options.
func TestReadHelpersRunOnTheReadOnlyPool(t *testing.T) {
	t.Parallel()
	s := transactionFixture(t, nil)
	ctx := t.Context()
	if _, err := s.exec(ctx, probeOperation, "INSERT INTO helper_probe (id, value) VALUES (1, 'stored')"); err != nil {
		t.Fatalf("exec: %v", err)
	}

	value, err := readValue(ctx, s, probeOperation, func(tx *sql.Tx) (string, error) {
		var value string
		err := tx.QueryRowContext(ctx, "SELECT value FROM helper_probe WHERE id = 1").Scan(&value)
		return value, err
	})
	if err != nil || value != "stored" {
		t.Fatalf("readValue = %q, %v; want stored, nil", value, err)
	}
	err = s.read(ctx, probeOperation, func(tx *sql.Tx) error { return insertProbe(ctx, tx, 2, "refused") })
	if err == nil {
		t.Fatal("a write inside a read transaction succeeded, want an error")
	}
	if got := strings.Join(probeValues(t, s), ","); got != "stored" {
		t.Fatalf("probes = %q, want only the stored row", got)
	}
}

// database/sql checks Done once before looking for a connection, then again
// after registering its queued request. This signal observes that real wait;
// Stats asserts that precondition rather than relying on scheduling.
type writerWaitingContext struct {
	context.Context
	calls   atomic.Int32
	waiting chan struct{}
}

func (c *writerWaitingContext) Done() <-chan struct{} {
	if c.calls.Add(1) == 2 {
		close(c.waiting)
	}
	return c.Context.Done()
}

// A write that waits for the writer logs the wait, the write that holds it logs
// the hold, and neither logs the other's time. A canceled wait is logged too.
func TestWriteWarnsOfTheWaitForTheWriterApartFromTheHold(t *testing.T) {
	t.Parallel()
	for _, canceled := range []bool{false, true} {
		t.Run(map[bool]string{false: "acquired", true: "canceled"}[canceled], func(t *testing.T) {
			t.Parallel()
			var nanos atomic.Int64
			var output bytes.Buffer
			s := transactionFixture(t, func(c *transactionConfig) {
				c.clock = func() time.Time { return time.Unix(0, nanos.Load()) }
				c.logger = slog.New(slog.NewTextHandler(&output, nil))
			})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			waitCtx, stopWait := context.WithCancel(ctx)
			defer stopWait()
			waiting := &writerWaitingContext{Context: waitCtx, waiting: make(chan struct{})}
			result := make(chan error, 1)
			err := s.write(ctx, "Holder", func(tx *sql.Tx) error {
				before := s.writer.Stats().WaitCount
				//nolint:contextcheck // waiting embeds ctx; observing Done preserves its cancellation and values, which the analyzer cannot trace through the wrapper.
				go func() {
					result <- s.write(waiting, "Waiter", func(tx *sql.Tx) error { return insertProbe(waiting, tx, 2, "waiter") })
				}()
				select {
				case <-waiting.waiting:
				case <-ctx.Done():
					return ctx.Err()
				}
				if s.writer.Stats().WaitCount != before+1 {
					return errors.New("the second write did not queue on the writer")
				}
				// The waiter has been waiting for as long as the holder holds the writer.
				nanos.Add(int64(2 * slowTransactionThreshold))
				if canceled {
					stopWait()
					if err := <-result; !errors.Is(err, context.Canceled) {
						return fmt.Errorf("canceled waiter: %w", err)
					}
				}
				return insertProbe(ctx, tx, 1, "holder")
			})
			if err != nil {
				t.Fatalf("holder write: %v", err)
			}
			if !canceled {
				if err := <-result; err != nil {
					t.Fatalf("waiter write: %v", err)
				}
			}
			logged := output.String()
			if strings.Count(logged, "level=WARN") != 2 {
				t.Fatalf("logged %q, want one wait and one hold warning", logged)
			}
			if !strings.Contains(logged, `msg="write transaction held for 2s" operation=Holder`) {
				t.Fatalf("logged %q, want a hold warning for the holder", logged)
			}
			if !strings.Contains(logged, `msg="waited 2s for the database writer" operation=Waiter`) {
				t.Fatalf("logged %q, want a wait warning for the waiter", logged)
			}
		})
	}
}

func TestWriteErrorsNameTheOperationOnce(t *testing.T) {
	t.Parallel()
	canceled, cancel := context.WithCancel(t.Context())
	cancel()

	for _, retried := range []bool{false, true} {
		s := transactionFixture(t, func(c *transactionConfig) {
			c.retryable = func(error) bool { return retried }
		})
		err := s.write(canceled, probeOperation, func(*sql.Tx) error { return nil })
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("write with a canceled context (retried %t) = %v, want context.Canceled", retried, err)
		}
		if n := strings.Count(err.Error(), probeOperation); n != 1 {
			t.Fatalf("write error %q names the operation %d times, want once", err, n)
		}
		if !strings.Contains(err.Error(), "acquire the database writer") {
			t.Fatalf("write error %q does not name the failed step", err)
		}
	}
}
