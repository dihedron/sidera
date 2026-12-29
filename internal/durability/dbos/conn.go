package dbos

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// errURL never quotes the URL: it may hold a password.
var errURL = errors.New("state.url: want postgres://USER@HOST/DATABASE?sslmode=verify-full, or a Unix socket: postgres:///DATABASE?host=/DIRECTORY")

// keepalives have the server find out within a minute that a controller's
// machine is gone or cut off; by itself it takes two hours. Until then the
// controller's locks stay, and nobody can take over its runs. It is not less
// than a minute because a controller that is cut off needs up to 46 seconds to
// notice and to stop its run, and two must not have the run at once.
var keepalives = map[string]string{
	"tcp_keepalives_idle":     "30",
	"tcp_keepalives_interval": "10",
	"tcp_keepalives_count":    "3",
	"tcp_user_timeout":        "60000", // milliseconds; for when an answer of the server is under way
}

// silence is how long a server may give no sign of life, not even of its
// kernel, before a connection to it fails, and whoever waits for it with it.
const silence = 20 * time.Second

// dialer connects to the database. Unlike that of pgx, its connections find
// out when the server's machine is gone or cut off. On a Unix socket the
// options do not exist, nor does the need.
var dialer = &net.Dialer{
	KeepAliveConfig: net.KeepAliveConfig{Enable: true, Idle: silence / 2, Interval: silence / 4, Count: 2},
	Control: func(network, _ string, c syscall.RawConn) error {
		if !strings.HasPrefix(network, "tcp") {
			return nil
		}
		return userTimeout(c, silence)
	},
}

// PoolConfig reads state.url. The password comes from state.password only,
// and a connection over the network is verified in full. The settings of
// keepalives apply unless the URL has its own.
func PoolConfig(raw, password string) (*pgxpool.Config, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" {
		return nil, errURL
	}
	if _, has := u.User.Password(); has || u.Query().Has("password") {
		return nil, errors.New("state.url holds a password: give it as state.password, a secret reference")
	}
	cfg, err := pgxpool.ParseConfig(raw)
	if err != nil {
		return nil, errURL
	}
	cc := cfg.ConnConfig
	type target struct {
		host     string
		verified bool
	}
	targets := []target{{cc.Host, cc.TLSConfig != nil && !cc.TLSConfig.InsecureSkipVerify && cc.TLSConfig.ServerName != ""}}
	for _, f := range cc.Fallbacks {
		targets = append(targets, target{f.Host, f.TLSConfig != nil && !f.TLSConfig.InsecureSkipVerify && f.TLSConfig.ServerName != ""})
	}
	for _, t := range targets {
		if network, _ := pgconn.NetworkAddress(t.host, 0); !t.verified && network != "unix" {
			return nil, errors.New("state.url: want sslmode=verify-full, or a Unix socket: the connection carries the run's records and the password")
		}
	}
	if password != "" {
		cc.Password = password
	}
	cc.DialFunc = dialer.DialContext
	for name, value := range keepalives {
		if _, has := cc.RuntimeParams[name]; !has {
			cc.RuntimeParams[name] = value
		}
	}
	return cfg, nil
}

// lockKey is the advisory lock of a run.
func lockKey(runID string) int64 {
	sum := sha256.Sum256([]byte("sidera run " + runID))
	return int64(binary.BigEndian.Uint64(sum[:8])) //nolint:gosec // any 64 bits will do
}

// ErrBusy is returned for a run that another controller works on.
var ErrBusy = errors.New("another controller works on this run")

// ErrAway is returned when the database does not answer before a run starts or
// goes on: nothing of the run was done, and it can be tried again.
var ErrAway = errors.New("the database does not answer")

// away marks an error that is about the way to the database, and not about the
// run: no connection, one that broke, or a server that stops, starts, or is a
// standby since a moment ago. An error of a context that ended is none.
func away(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	var connect *pgconn.ConnectError
	var network net.Error
	var answer *pgconn.PgError
	switch {
	case errors.As(err, &answer): // also inside a ConnectError: a wrong password stays one
		// class 08: connections; class 57P: the server stops or starts
		if !strings.HasPrefix(answer.Code, "08") && !strings.HasPrefix(answer.Code, "57P") && answer.Code != readOnly {
			return err
		}
	case errors.As(err, &connect), errors.As(err, &network), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
	default:
		return err
	}
	return fmt.Errorf("%w: %w", ErrAway, err)
}

// readOnly is the code of a write to a server that has become a standby.
const readOnly = "25006"

// busyWait is how long a run may look busy before it is: the server needs a
// moment to notice that a controller was killed, longer when it has much to do.
const busyWait = 3 * time.Second

// take asks for an advisory lock again and again until it gets it, or wait has
// passed. It does not wait in the server: DBOS makes indexes concurrently, and
// those wait for every statement that is running.
func take(ctx context.Context, conn *pgx.Conn, key int64, wait time.Duration) (got bool, err error) {
	for end := time.Now().Add(wait); ; {
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", key).Scan(&got); err != nil || got || time.Now().After(end) {
			return got, err
		}
		select {
		case <-ctx.Done():
			return false, context.Cause(ctx)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// lock takes the run's advisory lock on a connection of its own, which holds
// it until it closes.
func lock(ctx context.Context, cfg *pgx.ConnConfig, runID string) (*pgx.Conn, error) {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	got, err := take(ctx, conn, lockKey(runID), busyWait)
	if err != nil {
		_ = conn.Close(ctx)
		return nil, fmt.Errorf("state: lock run %s: %w", runID, err)
	}
	if !got {
		_ = conn.Close(ctx)
		return nil, fmt.Errorf("run %s: %w", runID, ErrBusy)
	}
	return conn, nil
}

// migrating waits for its turn to make or upgrade the tables, which two
// controllers must not do at once.
func migrating(ctx context.Context, conn *pgx.Conn) (done func(), err error) {
	key := lockKey("/migrate") // no run has a slash in its ID
	if _, err := take(ctx, conn, key, math.MaxInt64); err != nil {
		return nil, fmt.Errorf("state: %w", err)
	}
	// a connection that breaks here has lost both locks, which watch finds
	return func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", key) }, nil
}

// watch reports the loss of the connection that holds the lock.
func watch(ctx context.Context, conn *pgx.Conn, every time.Duration, lost func(error)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		ping, cancel := context.WithTimeout(ctx, 2*every)
		err := conn.Ping(ping)
		cancel()
		if err != nil && ctx.Err() == nil {
			lost(fmt.Errorf("lost the lock on the run: %w", err))
			return
		}
	}
}

// ignoreEnv removes DBOS's own variables: they would override the version and
// the executor a run depends on, or send data to DBOS's cloud.
func ignoreEnv() {
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "DBOS_") {
			_ = os.Unsetenv(name)
		}
	}
}
