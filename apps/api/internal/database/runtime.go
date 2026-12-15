package database

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ProvisionTrialAPI is opt-in for a dedicated disposable PostgreSQL instance.
// Never interpolate a plaintext password into DDL, including failed statements.
func ProvisionTrialAPI(ctx context.Context, pool *pgxpool.Pool, password string) error {
	if !regexp.MustCompile("^[A-Za-z0-9]{32,64}$").MatchString(password) {
		return errors.New("invalid generated trial credential")
	}

	verifier, err := scramVerifier(password)
	if err != nil {
		return err
	}

	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}

	defer func() { _ = tx.Rollback(ctx) }()

	// Never take over an existing role with elevated permissions or memberships.
	var exists, unsafe bool

	err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_roles WHERE rolname='lambda_trial_api'),
 EXISTS(SELECT FROM pg_roles r WHERE r.rolname='lambda_trial_api' AND
 (r.rolsuper OR r.rolcreatedb OR r.rolcreaterole OR r.rolreplication OR r.rolbypassrls
 OR EXISTS(SELECT FROM pg_auth_members m WHERE m.member=r.oid)
 OR shobj_description(r.oid,'pg_authid') IS DISTINCT FROM 'lambda-staging-trial'))`).Scan(&exists, &unsafe)
	if err != nil || unsafe {
		return errors.New("cannot verify trial database role")
	}

	if !exists {
		if _, err = tx.Exec(ctx, `CREATE ROLE lambda_trial_api LOGIN NOINHERIT;
 COMMENT ON ROLE lambda_trial_api IS 'lambda-staging-trial'`); err != nil {
			return err
		}
	}

	if _, err = tx.Exec(ctx, "ALTER ROLE lambda_trial_api PASSWORD '"+verifier+"'"); err != nil {
		return errors.New("could not install trial credential")
	}

	if _, err = tx.Exec(ctx, `GRANT USAGE ON SCHEMA public TO lambda_trial_api;
 GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO lambda_trial_api;
 REVOKE ALL ON TABLE public.goose_db_version FROM lambda_trial_api;
 GRANT USAGE ON ALL SEQUENCES IN SCHEMA public TO lambda_trial_api`); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

func scramVerifier(password string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}

	const iterations = 4096

	key, err := pbkdf2.Key(sha256.New, password, salt, iterations, 32)
	if err != nil {
		return "", err
	}

	derive := func(label string) []byte {
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(label))

		return mac.Sum(nil)
	}

	stored := sha256.Sum256(derive("Client Key"))
	encode := base64.StdEncoding.EncodeToString

	return fmt.Sprintf(
		"SCRAM-SHA-256$%d:%s$%s:%s",
		iterations,
		encode(salt),
		encode(stored[:]),
		encode(derive("Server Key")),
	), nil
}
