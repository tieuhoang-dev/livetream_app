package products

import (
	"context"
	"database/sql"
	"reflect"
	"strings"
	"testing"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"livesteam_app/internal/models"
)

type recordingConnPool struct {
	lastQuery  string
	lastArgs   []any
	affected   int64
}

type rowsAffectedResult int64

func (r rowsAffectedResult) LastInsertId() (int64, error) { return 0, nil }
func (r rowsAffectedResult) RowsAffected() (int64, error) { return int64(r), nil }

func (p *recordingConnPool) PrepareContext(context.Context, string) (*sql.Stmt, error) {
	return nil, nil
}

func (p *recordingConnPool) ExecContext(_ context.Context, query string, args ...interface{}) (sql.Result, error) {
	p.lastQuery = query
	p.lastArgs = append([]any(nil), args...)
	return rowsAffectedResult(p.affected), nil
}

func (p *recordingConnPool) QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error) {
	return nil, nil
}

func (p *recordingConnPool) QueryRowContext(context.Context, string, ...interface{}) *sql.Row {
	return nil
}

func openMySQLWithPool(t *testing.T, pool gorm.ConnPool, dryRun bool) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(mysql.New(mysql.Config{
		Conn:                      pool,
		SkipInitializeWithVersion: true,
	}), &gorm.Config{DryRun: dryRun, DisableAutomaticPing: true})
	if err != nil {
		t.Fatalf("open gorm with stub pool: %v", err)
	}
	return db
}

func TestRestoreCatalogStockBatchSQLIsSortedAndUnscoped(t *testing.T) {
	pool := &recordingConnPool{affected: 2}
	db := openMySQLWithPool(t, pool, false)

	err := RestoreCatalogStockBatchTx(db, map[string]int{
		"prod-z": 5,
		"prod-a": 3,
		"prod-0": 0, // zero delta must be skipped
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.Contains(pool.lastQuery, "deleted_at") {
		t.Fatalf("stock restoration must remain unscoped for soft-deleted products: %s", pool.lastQuery)
	}
	if !strings.Contains(pool.lastQuery, "CASE id WHEN ? THEN ? WHEN ? THEN ? END") {
		t.Fatalf("expected batched CASE expression, got: %s", pool.lastQuery)
	}
	wantVars := []any{"prod-a", 3, "prod-z", 5, "prod-a", "prod-z"}
	if !reflect.DeepEqual(pool.lastArgs, wantVars) {
		t.Fatalf("expected PK-sorted args %v, got %v", wantVars, pool.lastArgs)
	}

	// Verify missing product detection when RowsAffected < len(ids).
	pool.affected = 1
	if err := RestoreCatalogStockBatchTx(db, map[string]int{"prod-a": 1, "prod-missing": 2}); err == nil || err.Error() != "product_not_found" {
		t.Fatalf("expected product_not_found on partial update, got %v", err)
	}
}

func TestGetProductProjectsColumnsWithoutOrderBy(t *testing.T) {
	db := openMySQLWithPool(t, &recordingConnPool{}, true)
	var product models.Product
	stmt := db.Select(productPublicColumns).Take(&product, "id = ?", "prod-1").Statement
	sqlStr := stmt.SQL.String()
	if strings.Contains(strings.ToUpper(sqlStr), "ORDER BY") {
		t.Fatalf("Take on primary key must not emit ORDER BY: %s", sqlStr)
	}
	if strings.Contains(sqlStr, "price_at_purchase") {
		t.Fatalf("expected unused legacy column price_at_purchase to be excluded: %s", sqlStr)
	}
}
