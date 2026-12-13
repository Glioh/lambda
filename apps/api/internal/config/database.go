package config

import (
	"fmt"
	"strconv"
	"time"
)

// DatabasePool is one process's PostgreSQL connection budget. Every field is explicit so a
// replica's share of the database's max_connections is known instead of following pgx's
// max(4, NumCPU) default. The budget for a deployment is
// api replicas × API.MaxConns + worker replicas × Worker.MaxConns (+ migrations and tools).
type DatabasePool struct {
	// MaxConns caps open connections. Acquire waits (bounded by the caller's context) when all
	// are busy, so a full pool queues work instead of failing it.
	MaxConns int32
	// MinConns keeps warm connections open so the first requests after idle avoid a dial.
	MinConns int32
	// MaxConnLifetime recycles connections so server-side memory and load-balancer
	// rebalancing stay bounded; pgx adds up to 10% jitter so a replica does not reconnect at once.
	MaxConnLifetime time.Duration
	// MaxConnIdleTime closes connections idle longer than this, returning a burst's extra
	// connections to the shared budget.
	MaxConnIdleTime time.Duration
	// HealthCheckPeriod is how often idle connections are checked and MinConns restored.
	HealthCheckPeriod time.Duration
}

// DatabasePools holds the resolved pool budget for each process role. cmd/api uses API and
// cmd/worker uses Worker; both read the same DATABASE_* overrides from their own environment.
type DatabasePools struct {
	API    DatabasePool
	Worker DatabasePool
}

// Pool bounds. MaxConns stays far below PostgreSQL's default max_connections of 100 per
// process; anything larger is almost certainly a typo for a deployment-wide number.
const (
	maxPoolConns       = 200
	minConnLifetime    = time.Minute
	maxConnLifetime    = 24 * time.Hour
	minConnIdleTime    = 10 * time.Second
	minHealthCheck     = time.Second
	maxHealthCheckTime = 10 * time.Minute
)

// DefaultAPIPool sizes an API replica: request transactions are short and never span inference
// or streaming (ARCHITECTURE.md §4), so a modest pool serves many concurrent streams.
func DefaultAPIPool() DatabasePool {
	return DatabasePool{
		MaxConns: 16, MinConns: 2, MaxConnLifetime: 30 * time.Minute,
		MaxConnIdleTime: 5 * time.Minute, HealthCheckPeriod: 30 * time.Second,
	}
}

// DefaultWorkerPool sizes a Temporal worker: activities hold a connection only for their short
// transactions, and the worker runs at most 16 activities per queue, so a smaller pool suffices
// and a saturated pool delays activities instead of failing them.
func DefaultWorkerPool() DatabasePool {
	return DatabasePool{
		MaxConns: 10, MinConns: 1, MaxConnLifetime: 30 * time.Minute,
		MaxConnIdleTime: 5 * time.Minute, HealthCheckPeriod: 30 * time.Second,
	}
}

// LoadDatabasePools applies DATABASE_MAX_CONNS, DATABASE_MIN_CONNS, DATABASE_MAX_CONN_LIFETIME,
// DATABASE_MAX_CONN_IDLE_TIME and DATABASE_HEALTH_CHECK_PERIOD (Go durations such as "30m") to
// both role defaults and validates each result. Unset variables keep the role default.
// These settings override any pool_* parameters in DATABASE_URL.
func LoadDatabasePools(getenv func(string) string) (DatabasePools, error) {
	api, worker := DefaultAPIPool(), DefaultWorkerPool()

	for _, setting := range []struct {
		name string
		set  func(string) error
	}{
		{"DATABASE_MAX_CONNS", func(v string) error {
			n, err := poolConns(v)
			api.MaxConns, worker.MaxConns = n, n

			return err
		}},
		{"DATABASE_MIN_CONNS", func(v string) error {
			n, err := poolConns(v)
			api.MinConns, worker.MinConns = n, n

			return err
		}},
		{"DATABASE_MAX_CONN_LIFETIME", func(v string) error {
			d, err := time.ParseDuration(v)
			api.MaxConnLifetime, worker.MaxConnLifetime = d, d

			return err
		}},
		{"DATABASE_MAX_CONN_IDLE_TIME", func(v string) error {
			d, err := time.ParseDuration(v)
			api.MaxConnIdleTime, worker.MaxConnIdleTime = d, d

			return err
		}},
		{"DATABASE_HEALTH_CHECK_PERIOD", func(v string) error {
			d, err := time.ParseDuration(v)
			api.HealthCheckPeriod, worker.HealthCheckPeriod = d, d

			return err
		}},
	} {
		if value := getenv(setting.name); value != "" {
			if err := setting.set(value); err != nil {
				return DatabasePools{}, fmt.Errorf("invalid %s: %q", setting.name, value)
			}
		}
	}

	if err := api.Validate(); err != nil {
		return DatabasePools{}, fmt.Errorf("invalid API database pool: %w", err)
	}

	if err := worker.Validate(); err != nil {
		return DatabasePools{}, fmt.Errorf("invalid worker database pool: %w", err)
	}

	return DatabasePools{API: api, Worker: worker}, nil
}

func poolConns(value string) (int32, error) {
	n, err := strconv.ParseInt(value, 10, 32)

	return int32(n), err
}

// Validate rejects a pool that cannot work or is outside the documented bounds.
func (p DatabasePool) Validate() error {
	switch {
	case p.MaxConns < 1 || p.MaxConns > maxPoolConns:
		return fmt.Errorf("DATABASE_MAX_CONNS must be between 1 and %d, got %d", maxPoolConns, p.MaxConns)
	case p.MinConns < 0 || p.MinConns > p.MaxConns:
		return fmt.Errorf("DATABASE_MIN_CONNS must be between 0 and max conns %d, got %d", p.MaxConns, p.MinConns)
	case p.MaxConnLifetime < minConnLifetime || p.MaxConnLifetime > maxConnLifetime:
		return fmt.Errorf("DATABASE_MAX_CONN_LIFETIME must be between %s and %s", minConnLifetime, maxConnLifetime)
	case p.MaxConnIdleTime < minConnIdleTime || p.MaxConnIdleTime > p.MaxConnLifetime:
		return fmt.Errorf("DATABASE_MAX_CONN_IDLE_TIME must be between %s and the max conn lifetime", minConnIdleTime)
	case p.HealthCheckPeriod < minHealthCheck || p.HealthCheckPeriod > maxHealthCheckTime:
		return fmt.Errorf("DATABASE_HEALTH_CHECK_PERIOD must be between %s and %s", minHealthCheck, maxHealthCheckTime)
	default:
		return nil
	}
}
