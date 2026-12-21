package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/jackc/pgx/v5"
)

// WithDatabase rewrites rawURL to target database name, clearing RawPath and
// stripping any dbname/database query parameters, and verifies pgx parses the requested database.
func WithDatabase(rawURL, name string) (string, error) {
	out, err := withDatabase(rawURL, name)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(out)
	if err != nil {
		return "", err
	}
	q := u.Query()
	changed := false
	for k := range q {
		if strings.EqualFold(k, "dbname") || strings.EqualFold(k, "database") {
			q.Del(k)
			changed = true
		}
	}
	if changed {
		u.RawQuery = q.Encode()
		out = u.String()
	}
	cfg, err := pgx.ParseConfig(out)
	if err != nil {
		return "", err
	}
	if cfg.Database != name {
		return "", fmt.Errorf("resolved database %q does not match requested %q", cfg.Database, name)
	}
	return out, nil
}

// MakeTarget validates a PostgreSQL URL and resolves loopback container defaults.
func MakeTarget(part, rawURL, container, defaultContainer string) (Target, error) {
	return makeTarget(part, rawURL, container, defaultContainer)
}

// SameDatabase reports whether a and b resolve to the same database on any shared host:port.
func SameDatabase(a, b Target) bool {
	return sameDatabase(a, b)
}

// CheckClient verifies that program (or a configured Docker container) is runnable for target.
func CheckClient(target Target, program string) error {
	return newPostgresBackend().CheckClients(target, program)
}

// Connect opens a pgx connection to database (defaulting to target.Database) with application_name set.
func Connect(ctx context.Context, target Target, database, appName string) (*pgx.Conn, error) {
	cfg, err := pgx.ParseConfig(target.URL)
	if err != nil {
		return nil, targetError(target, "parse database configuration", err)
	}
	if database != "" {
		cfg.Database = database
	}
	cfg.RuntimeParams["application_name"] = appName
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, targetError(target, "connect to the database", err)
	}
	return conn, nil
}

// AdminConnect opens a maintenance connection (postgres or template1) for target.
func AdminConnect(ctx context.Context, target Target, avoid ...string) (*pgx.Conn, error) {
	return newPostgresBackend().admin(ctx, target, avoid...)
}

// CreateDatabase creates a temporary database on target's server.
func CreateDatabase(ctx context.Context, target Target, name string) error {
	return newPostgresBackend().Create(ctx, target, name)
}

// DropDatabase drops a temporary database on target's server (WITH FORCE fallback).
func DropDatabase(ctx context.Context, target Target, name string) error {
	return newPostgresBackend().Drop(ctx, target, name)
}

// DatabaseExists reports whether a database named name exists on target's server.
func DatabaseExists(ctx context.Context, target Target, name string) (bool, error) {
	return newPostgresBackend().Exists(ctx, target, name)
}

// SwapStagedDatabases atomically installs staged hub (and optional built-in manager)
// databases under their target names, parking any prior databases aside and rolling back
// cleanly on failure.
func SwapStagedDatabases(ctx context.Context, hub Target, hubStage string, manager Target, managerStage string, hasManager bool) (prevHub, prevManager string, err error) {
	op := NewOperator()
	if hasManager {
		outcome, sErr := op.swapDatabases(ctx, hub, manager, hubStage, managerStage)
		if sErr != nil {
			return "", "", sErr
		}
		prev := outcome.previous()
		return prev[0], prev[1], nil
	}
	notInstalled := knowing(func(l layout) bool { return l.bundle == atStage && l.original != atAside })
	part := &swapPart{target: hub, label: "hub", role: "h", stage: hubStage, known: notInstalled}
	if iErr := op.install(ctx, part); iErr != nil {
		_, rErr := op.rollBack([]*swapPart{part}, iErr)
		return "", "", rErr
	}
	return part.outcome().parked, "", nil
}

// DumpSnapshot streams a custom-format pg_dump pinned to an exported PostgreSQL snapshot into dst.
func DumpSnapshot(ctx context.Context, target Target, snapshot string, dst io.Writer) error {
	return newPostgresBackend().runClient(ctx, target, target.Database, nil, dst,
		"pg_dump", "--no-password", "--format=custom", "--no-owner", "--no-acl", "--snapshot="+snapshot)
}

// RestoreFile restores a custom-format pg_dump file into database on target's server.
func RestoreFile(ctx context.Context, target Target, database, dumpPath string) error {
	if database == "" || strings.Contains(database, "=") || strings.Contains(database, "://") {
		return errors.New("refusing to restore into a database name libpq would read as a connection string")
	}
	in, err := os.Open(dumpPath)
	if err != nil {
		return err
	}
	defer in.Close()
	return newPostgresBackend().runClient(ctx, target, database, in, io.Discard,
		"pg_restore", "--no-password", "--format=custom", "--exit-on-error", "--no-owner", "--no-acl", "--dbname="+database)
}

// RedactTarget scrubs URLs, passwords, and extra secrets from text.
func RedactTarget(text string, targets []Target, extra ...string) string {
	secrets := append([]string(nil), extra...)
	for _, t := range targets {
		secrets = append(secrets, targetSecrets(t)...)
	}
	return redact(text, secrets...)
}
