package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	sqlite3 "github.com/mattn/go-sqlite3"
)

const (
	sorterDataBudget    = 64 << 20
	temporaryDataBudget = 256 << 20
	spillPollInterval   = 5 * time.Millisecond
)

var (
	ErrTooMuchTemporaryData = errors.New("query stopped: SQLite temporary data grew past")
	ErrTemporaryDataUnknown = errors.New("query stopped: ohya cannot measure the SQLite temporary data of this process")
)

const (
	sorterDataAdvice    = "sort or deduplicate fewer rows: put a WHERE or a LIMIT before the ORDER BY, the DISTINCT, the UNION, or the GROUP BY"
	temporaryDataAdvice = "store fewer rows in a temporary structure: add WHERE or LIMIT before the CTE, the UNION, the DISTINCT, the IN list, or the GROUP BY"
)

func unknownTemporaryData(err error) error {
	return fmt.Errorf("%w: %w", ErrTemporaryDataUnknown, err)
}

type spillRun struct {
	cancel   context.CancelFunc
	baseline int64
	budget   int
	exceeded bool
	failed   error
}

func (r *spillRun) refusal() error {
	advice := temporaryDataAdvice
	if r.budget == sorterDataBudget {
		advice = sorterDataAdvice
	}
	return fmt.Errorf("%w %d MiB; %s", ErrTooMuchTemporaryData, r.budget>>20, advice)
}

type spillWatcher struct {
	ensure  func() (string, error)
	dir     string
	mu      sync.Mutex
	runs    map[*spillRun]struct{}
	polling bool
}

func newSpillWatcher(ensure func() (string, error)) *spillWatcher {
	return &spillWatcher{ensure: ensure, runs: map[*spillRun]struct{}{}}
}

func (w *spillWatcher) watch(ctx context.Context, budget int) (context.Context, *spillRun, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	baseline, err := w.measure()
	if err != nil {
		return ctx, nil, unknownTemporaryData(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	run := &spillRun{cancel: cancel, baseline: baseline, budget: budget}
	w.runs[run] = struct{}{}
	if !w.polling {
		w.polling = true
		go w.poll()
	}
	return ctx, run, nil
}

func (w *spillWatcher) unwatch(run *spillRun) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.runs, run)
	run.cancel()
}

func (w *spillWatcher) stopped(run *spillRun, err error) error {
	if run == nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case run.failed != nil:
		return run.failed
	case run.exceeded && errors.Is(err, context.Canceled):
		return run.refusal()
	}
	return err
}

func (w *spillWatcher) measure() (int64, error) {
	total, err := temporaryDataBytes(w.dir)
	if err == nil {
		return total, nil
	}
	dir, err := w.ensure()
	if err != nil {
		return 0, err
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	w.dir = dir
	return temporaryDataBytes(w.dir)
}

func (w *spillWatcher) poll() {
	for {
		time.Sleep(spillPollInterval)
		w.mu.Lock()
		if len(w.runs) == 0 {
			w.polling = false
			w.mu.Unlock()
			return
		}
		total, err := w.measure()
		for run := range w.runs {
			switch {
			case err != nil:
				run.failed = unknownTemporaryData(err)
				run.cancel()
			case total-run.baseline > int64(run.budget):
				run.exceeded = true
				run.cancel()
			}
		}
		w.mu.Unlock()
	}
}

func temporaryDataBytes(dir string) (int64, error) {
	descriptors, err := os.ReadDir("/proc/self/fd")
	if err != nil && runtime.GOOS == "linux" {
		return 0, fmt.Errorf("read the open files of this process: %w", err)
	}
	var total int64
	prefix := dir + "/"
	for _, descriptor := range descriptors {
		path := "/proc/self/fd/" + descriptor.Name()
		target, err := os.Readlink(path)
		if err != nil || !strings.HasPrefix(target, prefix) {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		total += info.Size()
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0, fmt.Errorf("read the SQLite temporary directory %s: %w", dir, err)
	}
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			continue
		}
		total += info.Size()
	}
	return total, nil
}

func setReaderPragma(ctx context.Context, sqliteConn *sqlite3.SQLiteConn, authorize func(int, string, string, string) int, statement string) error {
	sqliteConn.RegisterAuthorizer(nil)
	_, err := sqliteConn.ExecContext(ctx, statement, nil)
	sqliteConn.RegisterAuthorizer(authorize)
	return err
}

func restoreReaderCache(ctx context.Context, sqliteConn *sqlite3.SQLiteConn, authorize func(int, string, string, string) int) error {
	err := setReaderPragma(ctx, sqliteConn, authorize, fmt.Sprintf("PRAGMA cache_size = -%d", defaultCacheKiB))
	if err != nil {
		return err
	}
	return setReaderPragma(ctx, sqliteConn, authorize, "PRAGMA shrink_memory")
}
