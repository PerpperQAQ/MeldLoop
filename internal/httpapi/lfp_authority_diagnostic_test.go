package httpapi

// Opt-in test instrumentation only. It records fixed phase labels and durations,
// never SQL, query parameters, grants, tokens, DSNs or task contents.
import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"agentflow/internal/domain"
	rt "agentflow/internal/runtime"
	mysqlDriver "github.com/go-sql-driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type lfpAuthTraceKey struct{}
type lfpAuthSpan struct {
	Phase     string  `json:"phase"`
	StartMS   float64 `json:"start_ms"`
	ElapsedMS float64 `json:"elapsed_ms"`
	Error     bool    `json:"error"`
}
type lfpAuthTrace struct {
	mu    sync.Mutex
	start time.Time
	spans []lfpAuthSpan
}

func (t *lfpAuthTrace) add(phase string, start time.Time, err error) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.spans) < 64 {
		t.spans = append(t.spans, lfpAuthSpan{phase, float64(start.Sub(t.start).Microseconds()) / 1000, float64(time.Since(start).Microseconds()) / 1000, err != nil})
	}
}
func lfpTraceFrom(ctx context.Context) *lfpAuthTrace {
	v, _ := ctx.Value(lfpAuthTraceKey{}).(*lfpAuthTrace)
	return v
}
func lfpQueryPhase(query string) string {
	q := strings.ToLower(query)
	switch {
	case strings.Contains(q, "lfp_project_fence"):
		return "project_fence"
	case strings.Contains(q, "lfp_authorization_snapshot"):
		return "authorization_snapshot"
	case strings.Contains(q, "pm_admissions") && strings.Contains(q, "for share"):
		return "admission_row_lock"
	case strings.Contains(q, "pm_admissions"):
		return "admission_lookup"
	case strings.Contains(q, "pm_projects"):
		return "project_row_lock"
	case strings.Contains(q, "pm_grants"):
		return "grant_row_lock"
	case strings.Contains(q, "pm_connections"):
		return "connection_lookup"
	default:
		return "other"
	}
}

type lfpAuthLogger struct{ logger.Interface }

func (l lfpAuthLogger) LogMode(level logger.LogLevel) logger.Interface {
	return lfpAuthLogger{l.Interface.LogMode(level)}
}
func (l lfpAuthLogger) Trace(ctx context.Context, begin time.Time, fc func() (string, int64), err error) {
	if t := lfpTraceFrom(ctx); t != nil {
		q, _ := fc()
		t.add("gorm_"+lfpQueryPhase(q), begin, err)
	}
}

// A traced transaction checks out the same database/sql pool explicitly, so pool
// acquisition can be distinguished from BEGIN/SQL/COMMIT. No connection settings,
// transaction isolation, SQL or deadlines are changed. Untraced callers delegate.
type lfpAuthPool struct{ *sql.DB }

func (p *lfpAuthPool) GetDBConn() (*sql.DB, error) { return p.DB, nil }

func (p *lfpAuthPool) BeginTx(ctx context.Context, o *sql.TxOptions) (gorm.ConnPool, error) {
	t := lfpTraceFrom(ctx)
	if t == nil {
		return p.DB.BeginTx(ctx, o)
	}
	begin := time.Now()
	c, e := p.DB.Conn(ctx)
	t.add("pool_acquire", begin, e)
	if e != nil {
		return nil, e
	}
	begin = time.Now()
	tx, e := c.BeginTx(ctx, o)
	t.add("transaction_begin", begin, e)
	if e != nil {
		c.Close()
		return nil, e
	}
	return &lfpAuthTx{tx, c, t}, nil
}

type lfpAuthTx struct {
	*sql.Tx
	conn  *sql.Conn
	trace *lfpAuthTrace
}

func (t *lfpAuthTx) QueryContext(ctx context.Context, q string, args ...any) (*sql.Rows, error) {
	begin := time.Now()
	r, e := t.Tx.QueryContext(ctx, q, args...)
	t.trace.add("driver_"+lfpQueryPhase(q), begin, e)
	return r, e
}
func (t *lfpAuthTx) ExecContext(ctx context.Context, q string, args ...any) (sql.Result, error) {
	begin := time.Now()
	r, e := t.Tx.ExecContext(ctx, q, args...)
	t.trace.add("driver_exec", begin, e)
	return r, e
}
func (t *lfpAuthTx) Commit() error {
	begin := time.Now()
	e := t.Tx.Commit()
	t.trace.add("transaction_commit", begin, e)
	t.conn.Close()
	return e
}
func (t *lfpAuthTx) Rollback() error {
	begin := time.Now()
	e := t.Tx.Rollback()
	t.trace.add("transaction_rollback", begin, e)
	t.conn.Close()
	return e
}
func lfpInstallAuthorityDiagnostics(t *testing.T, db *gorm.DB) *gorm.DB {
	t.Helper()
	if os.Getenv("LFP03_AUTHORITY_DIAGNOSTICS") != "1" {
		return db
	}
	pool, e := db.DB()
	if e != nil {
		t.Fatal(e)
	}
	v := db.Session(&gorm.Session{NewDB: true, Logger: lfpAuthLogger{logger.Discard}})
	v.ConnPool = &lfpAuthPool{pool}
	v.Statement.ConnPool = v.ConnPool
	return v
}

type lfpAuthObservation struct {
	Start             string        `json:"start"`
	ElapsedMS         float64       `json:"elapsed_ms"`
	DeadlineMS        float64       `json:"deadline_ms"`
	DeadlineExceeded  bool          `json:"deadline_exceeded"`
	Error             bool          `json:"error"`
	Spans             []lfpAuthSpan `json:"spans"`
	PoolBefore        sql.DBStats   `json:"pool_before"`
	PoolAfter         sql.DBStats   `json:"pool_after"`
	ProcessCPUSeconds float64       `json:"process_cpu_seconds"`
}
type lfpAuthObserver struct {
	inner   rt.LFPToolAuthority
	db      *sql.DB
	mu      sync.Mutex
	calls   []lfpAuthObservation
	dropped int
}

func lfpProcessCPU() float64 {
	var r syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &r) != nil {
		return 0
	}
	return float64(r.Utime.Sec+r.Stime.Sec) + float64(r.Utime.Usec+r.Stime.Usec)/1e6
}
func (a *lfpAuthObserver) AuthorizeTool(ctx context.Context, id string) (domain.PMAdmission, error) {
	start := time.Now()
	trace := &lfpAuthTrace{start: start}
	deadlineMS := float64(0)
	if d, ok := ctx.Deadline(); ok {
		deadlineMS = float64(time.Until(d).Microseconds()) / 1000
	}
	before := a.db.Stats()
	cpu := lfpProcessCPU()
	v, e := a.inner.AuthorizeTool(context.WithValue(ctx, lfpAuthTraceKey{}, trace), id)
	trace.mu.Lock()
	spans := append([]lfpAuthSpan{}, trace.spans...)
	trace.mu.Unlock()
	row := lfpAuthObservation{start.UTC().Format(time.RFC3339Nano), float64(time.Since(start).Microseconds()) / 1000, deadlineMS, ctx.Err() == context.DeadlineExceeded, e != nil, spans, before, a.db.Stats(), lfpProcessCPU() - cpu}
	a.mu.Lock()
	if len(a.calls) < 2000 {
		a.calls = append(a.calls, row)
	} else {
		a.dropped++
	}
	a.mu.Unlock()
	return v, e
}
func lfpObservedAuthority(t *testing.T, inner rt.LFPToolAuthority, db *gorm.DB) rt.LFPToolAuthority {
	t.Helper()
	if os.Getenv("LFP03_AUTHORITY_DIAGNOSTICS") != "1" {
		return inner
	}
	pool, e := db.DB()
	if e != nil {
		t.Fatal(e)
	}
	a := &lfpAuthObserver{inner: inner, db: pool}
	// Separate observation connection so sampling never consumes the authority
	// pool. Queries are read-only, aggregate and restricted to this test schema.
	monitor, e := lfpOpenServerMonitor()
	if e != nil {
		t.Fatal("diagnostic monitor open failed")
	}
	monitor.SetMaxOpenConns(1)
	monitor.SetMaxIdleConns(1)
	serverStop, serverDone := make(chan struct{}), make(chan struct{})
	var serverSamples []lfpServerSample
	go func() {
		defer close(serverDone)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-serverStop:
				return
			case <-ticker.C:
				if len(serverSamples) < 2000 {
					serverSamples = append(serverSamples, lfpSampleServer(monitor))
				}
			}
		}
	}()
	start := time.Now()
	stop := make(chan struct{})
	done := make(chan struct{})
	lag := time.Duration(0)
	ticks := 0
	go func() {
		defer close(done)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case planned := <-ticker.C:
				d := time.Since(planned)
				if d > lag {
					lag = d
				}
				ticks++
			case <-stop:
				return
			}
		}
	}()
	t.Cleanup(func() {
		close(serverStop)
		<-serverDone
		monitor.Close()
		close(stop)
		<-done
		a.mu.Lock()
		defer a.mu.Unlock()
		out := os.Getenv("LFP02_EVIDENCE_DIR")
		name := fmt.Sprintf("authority-%d-%s.json", os.Getpid(), strings.ReplaceAll(t.Name(), "/", "-"))
		raw, _ := json.MarshalIndent(map[string]any{"test": t.Name(), "seconds": time.Since(start).Seconds(), "calls": a.calls, "dropped": a.dropped, "server_samples": serverSamples, "scheduler_probe": map[string]any{"period_ms": 20, "ticks": ticks, "max_lag_ms": float64(lag.Microseconds()) / 1000}, "limitations": "driver duration includes server execution, locks, transport and rescheduling; GORM duration additionally includes row decode; process CPU and pool snapshots are process aggregate when calls overlap; 100ms server lock samples may miss short waits; neither sample proves an old-run cause"}, "", "  ")
		if e := os.WriteFile(filepath.Join(out, name), append(raw, '\n'), 0600); e != nil {
			t.Error(e)
		}
	})
	return a
}

type lfpServerSample struct {
	At              time.Time `json:"at"`
	ElapsedMS       float64   `json:"elapsed_ms"`
	WaitingRows     int       `json:"waiting_rows"`
	WaitingMetadata int       `json:"waiting_metadata"`
	Errors          []string  `json:"errors,omitempty"`
}

func lfpOpenServerMonitor() (*sql.DB, error) {
	dsn := os.Getenv("LFP03_OBSERVER_DSN")
	if dsn == "" {
		dsn = os.Getenv("LFP_TEST_MYSQL_DSN")
	}
	c, e := mysqlDriver.ParseDSN(dsn)
	if e != nil || c.DBName != "lfp01_test" || c.Addr != "127.0.0.1:19315" {
		return nil, fmt.Errorf("invalid dedicated observation target")
	}
	return sql.Open("mysql", dsn)
}

func lfpSampleServer(db *sql.DB) lfpServerSample {
	start := time.Now()
	v := lfpServerSample{At: start.UTC()}
	for _, q := range []struct {
		label, sql string
		target     *int
	}{
		{"data_locks", "SELECT COUNT(*) FROM performance_schema.data_locks WHERE OBJECT_SCHEMA=DATABASE() AND LOCK_STATUS='WAITING'", &v.WaitingRows},
		{"metadata_locks", "SELECT COUNT(*) FROM performance_schema.metadata_locks WHERE OBJECT_SCHEMA=DATABASE() AND LOCK_STATUS='PENDING'", &v.WaitingMetadata},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		e := db.QueryRowContext(ctx, q.sql).Scan(q.target)
		cancel()
		if e != nil {
			code := "unavailable"
			var my *mysqlDriver.MySQLError
			if errors.As(e, &my) {
				code = fmt.Sprintf("mysql_%d", my.Number)
			} else if errors.Is(e, context.DeadlineExceeded) {
				code = "deadline"
			}
			v.Errors = append(v.Errors, q.label+":"+code)
		}
	}
	v.ElapsedMS = float64(time.Since(start).Microseconds()) / 1000
	return v
}

func TestLFP03AuthorityDiagnosticCalibration(t *testing.T) {
	f := newPMFixture(t)
	pool, e := sql.Open("mysql", os.Getenv("LFP_TEST_MYSQL_DSN"))
	if e != nil {
		t.Fatal(e)
	}
	defer pool.Close()
	pool.SetMaxOpenConns(1)
	t.Run("pool_wait", func(t *testing.T) {
		held, e := pool.Conn(context.Background())
		if e != nil {
			t.Fatal(e)
		}
		defer held.Close()
		trace := &lfpAuthTrace{start: time.Now()}
		ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), lfpAuthTraceKey{}, trace), 200*time.Millisecond)
		defer cancel()
		_, e = (&lfpAuthPool{pool}).BeginTx(ctx, nil)
		if !errors.Is(e, context.DeadlineExceeded) || len(trace.spans) != 1 || trace.spans[0].Phase != "pool_acquire" || !trace.spans[0].Error {
			t.Fatal("pool wait not isolated", e, trace.spans)
		}
		lfpEvidence(t, os.Getenv("LFP02_EVIDENCE_DIR"), "calibration-pool", trace.spans)
	})
	t.Run("project_row_lock", func(t *testing.T) {
		tx := f.s.DB.Begin()
		if tx.Error != nil {
			t.Fatal(tx.Error)
		}
		defer tx.Rollback()
		if e := tx.Exec("SELECT project_id FROM pm_projects WHERE project_id=? FOR UPDATE", f.project).Error; e != nil {
			t.Fatal(e)
		}
		trace := &lfpAuthTrace{start: time.Now()}
		ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), lfpAuthTraceKey{}, trace), time.Second)
		defer cancel()
		conn, e := (&lfpAuthPool{pool}).BeginTx(ctx, nil)
		if e != nil {
			t.Fatal(e)
		}
		probe := conn.(*lfpAuthTx)
		defer probe.Rollback()
		done := make(chan error, 1)
		go func() {
			rows, e := probe.QueryContext(ctx, "SELECT project_id FROM pm_projects WHERE project_id=? FOR SHARE", f.project)
			if rows != nil {
				rows.Close()
			}
			done <- e
		}()
		time.Sleep(200 * time.Millisecond)
		raw, e := lfpOpenServerMonitor()
		if e != nil {
			t.Fatal(e)
		}
		defer raw.Close()
		sample := lfpSampleServer(raw)
		e = <-done
		if !errors.Is(e, context.DeadlineExceeded) {
			t.Fatal("row lock did not reach bounded deadline", e)
		}
		if len(sample.Errors) == 0 && sample.WaitingRows < 1 {
			t.Fatal("server did not observe owned row lock", sample)
		}
		found := false
		for _, s := range trace.spans {
			if s.Phase == "driver_project_row_lock" && s.Error && s.ElapsedMS >= 700 {
				found = true
			}
		}
		if !found {
			t.Fatal("row lock not attributed to SQL span", trace.spans)
		}
		lfpEvidence(t, os.Getenv("LFP02_EVIDENCE_DIR"), "calibration-row-lock", map[string]any{"spans": trace.spans, "server": sample})
	})
}
