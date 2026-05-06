package migrator_test

import (
	"context"
	"crypto/rand"
	"database/sql"
	"fmt"
	"io/ioutil"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/pkg/errors"
	"gotest.tools/assert"
	"jaxf-github.fanatics.corp/wizards/b2b-hm-api/database"
)

func TestMigrate(t *testing.T) {
	t.Parallel()

	dir, mockDB, dbMock := testHelperSetupMigrations(t, 5, 2, false)

	// Test that it runs only the migrations with versions greater than current and fewer than the
	// value passed in to migrate to.
	// Test that it updates the current version in the db
	expectMigrateUp(dbMock, "3")
	expectMigrateUp(dbMock, "4")

	err := database.Migrate(context.Background(), testSpan(t), mockDB, "4", dir, false)
	assert.NilError(t, err)

	err = dbMock.ExpectationsWereMet()
	assert.NilError(t, err)
}

func TestMigrateAllTheWayUp(t *testing.T) {
	t.Parallel()

	dir, mockDB, dbMock := testHelperSetupMigrations(t, 5, 2, false)

	// Test that it runs only the migrations with versions greater than current and fewer than the
	// value passed in to migrate to.
	// Test that it updates the current version in the db
	expectMigrateUp(dbMock, "3")
	expectMigrateUp(dbMock, "4")
	expectMigrateUp(dbMock, "5")

	// empty string for the version
	err := database.Migrate(context.Background(), testSpan(t), mockDB, "", dir, false)
	assert.NilError(t, err)

	err = dbMock.ExpectationsWereMet()
	assert.NilError(t, err)
}

func TestMigrateDown(t *testing.T) {
	t.Parallel()
	// test a down migration

	dir, mockDB, dbMock := testHelperSetupMigrations(t, 3, 2, false)

	// Test that it runs only the migrations with versions fewer than or equal to current
	// Test that it updates the current version in the db
	expectMigrateDown(dbMock, "2")
	expectMigrateDown(dbMock, "1")

	err := database.Migrate(context.Background(), testSpan(t), mockDB, "0", dir, false)
	assert.NilError(t, err)

	err = dbMock.ExpectationsWereMet()
	assert.NilError(t, err)
}

func TestMigrateMarksDirtyOnFailure(t *testing.T) {
	t.Parallel()

	dir, mockDB, dbMock := testHelperSetupMigrations(t, 1, 0, false)

	version := "1"
	// expect that it inserts a "dirty" migration record
	dbMock.ExpectExec(regexp.QuoteMeta(
		"INSERT INTO migrations (version, dirty, migrated_at_utc) VALUES (?, ?, ?)",
	)).WithArgs(
		version,
		true,
		sqlmock.AnyArg(),
	).WillReturnResult(sqlmock.NewResult(1, 1))

	// expect that it fails to run the migration
	dbMock.ExpectExec(
		fmt.Sprintf("CREATE TABLE migration%s", version),
	).WillReturnError(errors.New("ded"))

	// do not expect that it updates the "dirty" record to not dirty

	err := database.Migrate(context.Background(), testSpan(t), mockDB, "4", dir, false)
	assert.ErrorContains(t, err, "ded")

	err = dbMock.ExpectationsWereMet()
	assert.NilError(t, err)
}

func TestMigrateFailsOnDirty(t *testing.T) {
	t.Parallel()

	dir, mockDB, dbMock := testHelperSetupMigrations(t, 3, 2, true)

	err := database.Migrate(context.Background(), testSpan(t), mockDB, "", dir, false)
	expectedMessage := "Migration version 1 and 2 marked as 'Dirty'"
	assert.ErrorContains(t, err, expectedMessage)

	err = dbMock.ExpectationsWereMet()
	assert.NilError(t, err)
}

func TestFailsOnMigratedWithNoFile(t *testing.T) {
	t.Parallel()

	rndStr := testHelperRandomString(t)
	dir := filepath.Join("/", "tmp", "htmkt_tests", rndStr)
	err := os.MkdirAll(dir, 0777)
	assert.NilError(t, err)

	mockDB, dbMock, err := sqlmock.New()
	assert.NilError(t, err)

	dbMock.ExpectExec("CREATE TABLE IF NOT EXISTS migrations").WillReturnResult(sqlmock.NewResult(1, 1))

	// Create two migration record in the DB without a matching file
	migRows := sqlmock.NewRows(
		[]string{"version", "dirty", "migrated_at_utc"},
	)
	migRows.AddRow("1", false, time.Now().UTC())
	migRows.AddRow("2", false, time.Now().UTC())
	dbMock.ExpectQuery(regexp.QuoteMeta("SELECT * FROM migrations")).WillReturnRows(migRows)

	err = database.Migrate(context.Background(), testSpan(t), mockDB, "", dir, false)
	expectedMessage := `does not have a matching migration file.
	Affected version(s): 1 and 2`
	assert.ErrorContains(t, err, expectedMessage)

	err = dbMock.ExpectationsWereMet()
	assert.NilError(t, err)
}

func TestFailsOnUnmigratedFile(t *testing.T) {
	t.Parallel()

	// create a migration file for versions 1 and 2
	rndStr := testHelperRandomString(t)
	dir := filepath.Join("/", "tmp", "htmkt_tests", rndStr)
	err := os.MkdirAll(dir, 0777)
	assert.NilError(t, err)

	for i := 1; i <= 3; i++ {
		stmt := []byte(fmt.Sprintf("CREATE TABLE migration%d", i))
		err = ioutil.WriteFile(filepath.Join(dir, fmt.Sprintf("%d_migration.up.sql", i)), stmt, os.FileMode(0600))
		assert.NilError(t, err)

		stmt = []byte(fmt.Sprintf("DROP TABLE migration%d", i))
		err = ioutil.WriteFile(filepath.Join(dir, fmt.Sprintf("%d_migration.down.sql", i)), stmt, os.FileMode(0600))
		assert.NilError(t, err)
	}

	mockDB, dbMock, err := sqlmock.New()
	assert.NilError(t, err)

	dbMock.ExpectExec("CREATE TABLE IF NOT EXISTS migrations").WillReturnResult(sqlmock.NewResult(1, 1))

	// create a record of 3 having been run, but not 1 or 2
	migRows := sqlmock.NewRows([]string{"version", "dirty", "migrated_at_utc"}).AddRow("3", false, time.Now().UTC())
	dbMock.ExpectQuery(regexp.QuoteMeta("SELECT * FROM migrations")).WillReturnRows(migRows)

	err = database.Migrate(context.Background(), testSpan(t), mockDB, "", dir, false)
	expectedMessage := "Missing migration version 1 and 2 in the database"
	assert.ErrorContains(t, err, expectedMessage)

	err = dbMock.ExpectationsWereMet()
	assert.NilError(t, err)
}

func TestForceMigrationsForcesOutOfOrderMigrations(t *testing.T) {
	t.Parallel()

	// create a migration file for versions 1 and 2
	rndStr := testHelperRandomString(t)
	dir := filepath.Join("/", "tmp", "htmkt_tests", rndStr)
	err := os.MkdirAll(dir, 0777)
	assert.NilError(t, err)

	for i := 1; i <= 3; i++ {
		stmt := []byte(fmt.Sprintf("CREATE TABLE migration%d", i))
		err = ioutil.WriteFile(filepath.Join(dir, fmt.Sprintf("%d_migration.up.sql", i)), stmt, os.FileMode(0600))
		assert.NilError(t, err)

		stmt = []byte(fmt.Sprintf("DROP TABLE migration%d", i))
		err = ioutil.WriteFile(filepath.Join(dir, fmt.Sprintf("%d_migration.down.sql", i)), stmt, os.FileMode(0600))
		assert.NilError(t, err)
	}

	mockDB, dbMock, err := sqlmock.New()
	assert.NilError(t, err)

	dbMock.ExpectExec("CREATE TABLE IF NOT EXISTS migrations").WillReturnResult(sqlmock.NewResult(1, 1))

	// create a record of 3 having been run, but not 1 or 2
	migRows := sqlmock.NewRows([]string{"version", "dirty", "migrated_at_utc"})
	migRows.AddRow("3", false, time.Now().UTC())
	dbMock.ExpectQuery(regexp.QuoteMeta("SELECT * FROM migrations")).WillReturnRows(migRows)

	expectMigrateUp(dbMock, "1")
	expectMigrateUp(dbMock, "2")

	err = database.Migrate(context.Background(), testSpan(t), mockDB, "", dir, true)
	assert.NilError(t, err)

	err = dbMock.ExpectationsWereMet()
	assert.NilError(t, err)
}

func TestForceMigrationsIgnoresMissingMigrationFiles(t *testing.T) {
	t.Parallel()

	// create a migration file for versions 1 and 2
	rndStr := testHelperRandomString(t)
	dir := filepath.Join("/", "tmp", "htmkt_tests", rndStr)
	err := os.MkdirAll(dir, 0777)
	assert.NilError(t, err)

	mockDB, dbMock, err := sqlmock.New()
	assert.NilError(t, err)

	dbMock.ExpectExec("CREATE TABLE IF NOT EXISTS migrations").WillReturnResult(sqlmock.NewResult(1, 1))

	// create a record of 1 having been run
	migRows := sqlmock.NewRows([]string{"version", "dirty", "migrated_at_utc"}).AddRow("1", false, time.Now().UTC())
	dbMock.ExpectQuery(regexp.QuoteMeta("SELECT * FROM migrations")).WillReturnRows(migRows)

	err = database.Migrate(context.Background(), testSpan(t), mockDB, "", dir, true)
	assert.NilError(t, err)

	err = dbMock.ExpectationsWereMet()
	assert.NilError(t, err)
}

func expectMigrateUp(dbMock sqlmock.Sqlmock, version string) {
	// expect that it inserts a "dirty" migration record
	dbMock.ExpectExec(regexp.QuoteMeta(
		"INSERT INTO migrations (version, dirty, migrated_at_utc) VALUES (?, ?, ?)",
	)).WithArgs(
		version,
		true,
		sqlmock.AnyArg(),
	).WillReturnResult(sqlmock.NewResult(1, 1))

	// expect that it runs the migration
	dbMock.ExpectExec(
		fmt.Sprintf("CREATE TABLE migration%s", version),
	).WillReturnResult(sqlmock.NewResult(1, 1))

	// expect that it updates the "dirty" record to not dirty
	dbMock.ExpectExec(regexp.QuoteMeta(
		"UPDATE migrations SET dirty = ?, migrated_at_utc = ? WHERE version = ?",
	)).WithArgs(
		false,
		sqlmock.AnyArg(),
		version,
	).WillReturnResult(sqlmock.NewResult(1, 1))
}

func expectMigrateDown(dbMock sqlmock.Sqlmock, version string) {
	// expect that it checks if the migration has been run already before starting
	dbMock.ExpectQuery(regexp.QuoteMeta(
		"SELECT COUNT(*) FROM migrations WHERE version = $1",
	)).WithArgs(version).WillReturnRows(sqlmock.NewRows([]string{"count"}).AddRow(1))

	// expect that it updates the migration record to "dirty" before running it
	dbMock.ExpectExec(regexp.QuoteMeta(
		"UPDATE migrations SET dirty = ?, migrated_at_utc = ? WHERE version = ?",
	)).WithArgs(
		true,
		sqlmock.AnyArg(),
		version,
	).WillReturnResult(sqlmock.NewResult(1, 1))

	// expect that it runs the migration
	dbMock.ExpectExec(
		fmt.Sprintf("DROP TABLE migration%s", version),
	).WillReturnResult(sqlmock.NewResult(1, 1))

	// expect that it deletes the migration record after migrating it down
	dbMock.ExpectExec(regexp.QuoteMeta("DELETE FROM migrations WHERE version = $1")).WithArgs(
		version,
	).WillReturnResult(sqlmock.NewResult(1, 1))
}

func testHelperRandomString(t *testing.T) string {
	t.Helper()

	const length = 8

	letters := []rune(
		"abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789",
	)

	s := make([]rune, length)
	for i := range s {
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(letters))))
		assert.NilError(t, err)

		s[i] = letters[int(n.Int64())]
	}

	return string(s)
}

func testHelperSetupMigrations(
	t *testing.T,
	numberOfMigrationsToCreate,
	numberOfRunMigrations int,
	dirty bool,
) (string, *sql.DB, sqlmock.Sqlmock) {
	t.Helper()

	rndStr := testHelperRandomString(t)
	dir := filepath.Join("/", "tmp", "htmkt_tests", rndStr)
	err := os.MkdirAll(dir, 0777)
	assert.NilError(t, err)

	for i := 1; i <= numberOfMigrationsToCreate; i++ {
		stmt := []byte(fmt.Sprintf("CREATE TABLE migration%d", i))
		err = ioutil.WriteFile(filepath.Join(dir, fmt.Sprintf("%d_migration.up.sql", i)), stmt, os.FileMode(0600))
		assert.NilError(t, err)

		stmt = []byte(fmt.Sprintf("DROP TABLE migration%d", i))
		err = ioutil.WriteFile(filepath.Join(dir, fmt.Sprintf("%d_migration.down.sql", i)), stmt, os.FileMode(0600))
		assert.NilError(t, err)
	}

	mockDB, dbMock, err := sqlmock.New()
	assert.NilError(t, err)

	dbMock.ExpectExec("CREATE TABLE IF NOT EXISTS migrations").WillReturnResult(sqlmock.NewResult(1, 1))

	// Test that it checks the current migration
	migRows := sqlmock.NewRows([]string{"version", "dirty", "migrated_at_utc"})

	for i := 1; i <= numberOfRunMigrations; i++ {
		migRows = migRows.AddRow(i, dirty, time.Now().UTC())
	}
	dbMock.ExpectQuery(regexp.QuoteMeta("SELECT * FROM migrations")).WillReturnRows(migRows)

	return dir, mockDB, dbMock
}
