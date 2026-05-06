package migrator

import (
	"context"
	"database/sql"
	"fmt"
	"io/ioutil"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pkg/errors"
)

const (
	migrationsCreateStmt = `CREATE TABLE
		IF NOT EXISTS migrations
		(version varchar(255) UNIQUE NOT NULL,
		dirty boolean NOT NULL,
		migrated_at_utc timestamp NOT NULL)`

	migrationsSelectStmt = `SELECT * FROM migrations`

	migrationStartedStmt = `INSERT INTO migrations
		(version, dirty, migrated_at_utc)
		VALUES (:version, :dirty, :migrated_at_utc)`

	versionUpdateStmt = `UPDATE migrations SET dirty = :dirty,
		migrated_at_utc = :migrated_at_utc
		WHERE version = :version`

	versionDownStmt = `DELETE FROM migrations
		WHERE version = $1`

	versionCountStmt = `SELECT COUNT(*) FROM migrations
		WHERE version = $1`

	fileParts = 3
)

type migrationDirection uint8

const (
	up migrationDirection = iota
	down
)

type migration struct {
	version   string
	name      string
	direction migrationDirection
	sql       string
}

// MigratedMigration represents the database record that represents a step in the database migrations that has
// already been migrated.
type MigratedMigration struct {
	Version       string    `db:"version"`
	Dirty         bool      `db:"dirty"`
	MigratedAtUTC time.Time `db:"migrated_at_utc"`
}

// Migrate gathers the migration files and runs them against the database.
func Migrate(
	ctx context.Context,
	dbConn *sql.DB,
	migrateToVersion string,
	dir string,
	forceMigrations bool,
) error {
	if err := createMigrationsTable(ctx, dbConn); err != nil {
		return err
	}

	migrated, err := getMigrated(ctx, dbConn)
	if err != nil {
		return err
	}

	files, err := ioutil.ReadDir(dir)
	if err != nil {
		msg := fmt.Sprintf("Error reading the migration files in %s.", dir)

		return errors.Wrap(err, msg)
	}

	allMigrations := []migration{}

	for _, f := range files {
		m, ok, err := migrationDetails(ctx, dir, f.Name())
		if err != nil {
			return err
		}

		if !ok {
			continue
		}

		allMigrations = append(allMigrations, m)
	}

	if err := validateMigrationHistory(ctx, allMigrations, migrated, forceMigrations); err != nil {
		return err
	}

	steps, err := determineSteps(ctx, allMigrations, migrated, migrateToVersion, forceMigrations)
	if err != nil {
		return err
	}

	for _, s := range steps {
		if err = migrate(ctx, dbConn, s); err != nil {
			return err
		}
	}

	return nil
}

func migrate(ctx context.Context, dbConn *sql.DB, step migration) error {
	if step.direction == up {
		if err := migrateUp(ctx, dbConn, step); err != nil {
			return err
		}
	} else {
		if err := migrateDown(ctx, dbConn, step); err != nil {
			return err
		}
	}

	return nil
}

func migrateUp(ctx context.Context, dbConn *sql.DB, step migration) error {
	if _, err := dbConn.NamedExecContext(ctx, migrationStartedStmt, MigratedMigration{
		Version:       step.version,
		Dirty:         true,
		MigratedAtUTC: time.Now().UTC(),
	}); err != nil {
		msg := fmt.Sprintf("Error inserting DIRTY migration version %s.", step.version)

		return errors.Wrap(err, msg)
	}

	if _, err := dbConn.ExecContext(ctx, step.sql); err != nil {
		msg := fmt.Sprintf("Error running migration: %s.", step.sql)

		return errors.Wrap(err, msg)
	}

	if _, err := dbConn.NamedExecContext(ctx, versionUpdateStmt, MigratedMigration{
		Version:       step.version,
		Dirty:         false,
		MigratedAtUTC: time.Now().UTC(),
	}); err != nil {
		msg := fmt.Sprintf("Error updating migration version %s.", step.version)

		return errors.Wrap(err, msg)
	}

	fmt.Printf("Migrated version %s %s.", step.version, step.direction)

	return nil
}

func migrateDown(ctx context.Context, dbConn *sql.DB, step migration) error {
	var count []int
	if err := dbConn.SelectContext(ctx, &count, versionCountStmt, step.version); err != nil {
		msg := fmt.Sprintf("Error getting count of migrations for version %s.", step.version)

		return errors.Wrap(err, msg)
	}

	if count[0] == 0 {
		fmt.Printf("Migration version %s does not exist. Skipping.", step.version)

		return nil
	}

	if _, err := dbConn.NamedExecContext(ctx, versionUpdateStmt, MigratedMigration{
		Version:       step.version,
		Dirty:         true,
		MigratedAtUTC: time.Now().UTC(),
	}); err != nil {
		msg := fmt.Sprintf("Error updating migration version %s.", step.version)

		return errors.Wrap(err, msg)
	}

	if _, err := dbConn.ExecContext(ctx, step.sql); err != nil {
		msg := fmt.Sprintf("Error running migration: %s.", step.sql)

		return errors.Wrap(err, msg)
	}

	if _, err := dbConn.ExecContext(ctx, versionDownStmt, step.version); err != nil {
		msg := fmt.Sprintf("Error inserting migration version %s.", step.version)

		return errors.Wrap(err, msg)
	}

	fmt.Printf("Migrated version %s %s.", step.version, step.direction)

	return nil
}

func migrationDetails(_ context.Context, dir, fileName string) (migration, bool, error) {
	p := strings.Split(fileName, ".")
	if len(p) != fileParts || p[len(p)-1] != "sql" {
		fmt.Printf("Malformed migration filename (should be [version]_[name].[up/down].sql): %s. Skipping.", fileName)

		return migration{}, false, nil
	}

	n := strings.SplitN(p[0], "_", 2)
	version, name := n[0], n[1]

	direction, err := newMigrationDirection(p[1])
	if err != nil {
		return migration{}, false, err
	}

	sql, err := ioutil.ReadFile(filepath.Join(dir, fileName))
	if err != nil {
		msg := fmt.Sprintf("Error reading migration file %s.", fileName)

		return migration{}, false, errors.Wrap(err, msg)
	}

	return migration{
		version:   version,
		name:      name,
		direction: direction,
		sql:       string(sql),
	}, true, nil
}

func newMigrationDirection(dirst string) (migrationDirection, error) {
	switch dirst {
	case "up":
		return up, nil
	case "down":
		return down, nil
	default:
		return down, errors.New(fmt.Sprintf("Invalid migration direction: %s.", dirst))
	}
}

func (d migrationDirection) String() string {
	switch d {
	case up:
		return "up"
	case down:
		return "down"
	}

	return ""
}

func determineSteps(
	_ context.Context,
	allMs []migration,
	migrated []MigratedMigration,
	to string,
	forceMigrations bool,
) ([]migration, error) {
	latest := lastVersion(migrated)

	direction := up
	if len(to) > 0 && to < latest {
		direction = down
	}

	ms := applicableMigrations(allMs, direction)

	// If no "to" version is specified, migrate to the last version
	if len(to) < 1 {
		if len(ms) > 0 {
			to = ms[len(ms)-1].version
		} else {
			to = "0"
		}
	}

	if latest == to {
		fmt.Printf("Migrations up to date at %s.", to)
	} else {
		fmt.Printf("Migrating %s from %s to %s.", direction, latest, to)
	}

	steps := []migration{}

	var missingMigratedVersions []string

	for _, m := range ms {
		if direction == up {
			if m.version <= latest { // This version should have already been run.
				if ok := migratedMigration(m.version, migrated); !ok {
					missingMigratedVersions = append(missingMigratedVersions, m.version)
					// This hasn't already been run
					// Add this to the steps to be run
					steps = append(steps, m)
				}

				continue
			}

			if m.version > to { // This version is higher than we're comfortable going.
				break
			}
		}

		if direction == down {
			if m.version <= to { // This version is lower than we want to go back to.
				break
			}

			if m.version > latest { // This version has not yet been run. Nothing do to.
				continue
			}
		}

		steps = append(steps, m)
	}

	if len(missingMigratedVersions) > 0 {
		msg := fmt.Sprintf(
			`Missing migration version %s in the database.
	It exists in the migrations folder, and later migrations have been run, but it has not.
	If it's easy to migrate down to an earlier version and back up, do that.
	Otherwise, maybe run it manually and add a record in the migrations table.`,
			strings.Join(missingMigratedVersions, " and "),
		)

		if !forceMigrations {
			return []migration{}, errors.New(
				msg + "\n\tSet the DB_FORCE_MIGRATIONS flag/env/config var to force out of order migrations to run",
			)
		}

		fmt.Printf(msg + "\n\tForcing because DB_FORCE_MIGRATIONS is set")
	}

	return steps, nil
}

func applicableMigrations(origMs []migration, direction migrationDirection) []migration {
	ms := []migration{}

	for _, m := range origMs {
		if m.direction == direction {
			ms = append(ms, m)
		}
	}

	switch direction {
	case up:
		sort.Slice(ms, func(p, q int) bool {
			return ms[p].version < ms[q].version
		})
	case down:
		sort.Slice(ms, func(p, q int) bool {
			return ms[p].version > ms[q].version
		})
	}

	return ms
}

func createMigrationsTable(ctx context.Context, dbConn *sql.DB) error {
	fmt.Printf("Creating the migrations table if it does not already exist.")

	if _, err := dbConn.ExecContext(ctx, migrationsCreateStmt); err != nil {
		return errors.Wrap(err, "Error creating migrations table.")
	}

	return nil
}

func getMigrated(ctx context.Context, _ log.Span, dbConn *sql.DB) ([]MigratedMigration, error) {
	var ms []MigratedMigration

	if err := dbConn.SelectContext(ctx, &ms, migrationsSelectStmt); err != nil {
		return ms, errors.Wrap(err, "Error selecting previously migrated migrations.")
	}

	return ms, nil
}

func lastVersion(migrated []MigratedMigration) string {
	latest := "0"

	for _, m := range migrated {
		if m.Version > latest {
			latest = m.Version
		}
	}

	return latest
}

func migratedMigration(version string, migrated []MigratedMigration) bool {
	for _, mm := range migrated {
		if version == mm.Version {
			return true
		}
	}

	return false
}

func validateMigrationHistory(_ context.Context, ms []migration, mms []MigratedMigration, forceMigrations bool) error {
	var (
		dirtyVersions        []string
		missingFilesVersions []string
	)

	for _, mm := range mms {
		if mm.Dirty {
			dirtyVersions = append(dirtyVersions, mm.Version)
		}

		foundMatching := false

		for _, m := range ms {
			if m.version == mm.Version {
				foundMatching = true
			}
		}

		if !foundMatching {
			missingFilesVersions = append(missingFilesVersions, mm.Version)
		}
	}

	var errorMsgs []string

	if len(dirtyVersions) > 0 {
		msg := fmt.Sprintf(`Migration version %s marked as 'Dirty'. An error occurred while running the migration.
	Please fix the database and either delete the record from the migrations table or mark the 'Dirty'
	value as false.`, strings.Join(dirtyVersions, " and "))

		errorMsgs = append(errorMsgs, msg)
	}

	if len(missingFilesVersions) > 0 {
		msg := fmt.Sprintf(`A migration record exists in the database that does not have a matching migration file.
	Affected version(s): %s. This could indicate that a migration was run and then the file was removed.
	To resolve, either restore the migration file, or make sure the database is in an expected state and
	delete the migration record for that version.`, strings.Join(missingFilesVersions, " and "))
		if forceMigrations {
			fmt.Print(msg + "\n\tIgnoring because DB_FORCE_MIGRATIONS is set")
		} else {
			errorMsgs = append(errorMsgs, msg)
		}
	}

	if len(errorMsgs) > 0 {
		return errors.New(strings.Join(errorMsgs, "\n"))
	}

	return nil
}
