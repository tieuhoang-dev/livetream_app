package services

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	driver "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestBusinessRetryPolicy(t *testing.T) {
	ctx := context.Background()
	n := 0
	err := runBusinessRetries(ctx, func() (error, bool) {
		n++
		if n < 3 { return errors.New("retry fixture"), true }
		return nil, false
	})
	if err != nil || n != 3 { t.Fatal(n, err) }
	n = 0
	err = runBusinessRetries(ctx, func() (error, bool) { n++; return errors.New("retry fixture"), true })
	if !errors.Is(err, errTransactionBusy) || n != 3 { t.Fatal(n, err) }
	n = 0
	domain := errors.New("domain error")
	err = runBusinessRetries(ctx, func() (error, bool) { n++; return domain, false })
	if !errors.Is(err, domain) || n != 1 { t.Fatal(n, err) }
	cancelled, cancel := context.WithCancel(ctx)
	n = 0
	err = runBusinessRetries(cancelled, func() (error, bool) { n++; cancel(); return domain, true })
	if !errors.Is(err, context.Canceled) || n != 1 { t.Fatal(n, err) }
}

func TestBusinessTransactionRollbackBeforeRetry(t *testing.T) {
	dsn := os.Getenv("TEST_MYSQL_DSN")
	if dsn == "" { t.Skip("set TEST_MYSQL_DSN") }
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil { t.Fatal(err) }
	sqlDB, err := db.DB()
	if err != nil { t.Fatal(err) }
	defer sqlDB.Close()
	table := "tx_retry_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err = db.Exec("CREATE TABLE "+table+" (id INT PRIMARY KEY, quantity INT NOT NULL) ENGINE=InnoDB").Error; err != nil { t.Fatal(err) }
	defer func(){if err:=db.Exec("DROP TABLE "+table).Error;err!=nil{t.Error(err)}}()
	if err = db.Exec("INSERT INTO "+table+" VALUES (1,0)").Error; err != nil { t.Fatal(err) }
	for _, code := range []uint16{1213,1205} {
		n:=0
		err = businessTransaction(db, func(tx *gorm.DB) error {
			n++
			if err:=tx.Exec("UPDATE "+table+" SET quantity=quantity+1 WHERE id=1").Error;err!=nil{return err}
			// Inject a retryable driver error after a real SQL write. Verify
			// the first attempt is rolled back before the next attempt.
			if n==1 {return &driver.MySQLError{Number:code, Message:"injected"}}
			return nil
		})
		if err!=nil||n!=2{t.Fatal(code,n,err)}
	}
	var quantity int
	if err=db.Raw("SELECT quantity FROM "+table+" WHERE id=1").Scan(&quantity).Error;err!=nil||quantity!=2{t.Fatal("retry leaked a write",quantity,err)}
	n:=0
	err=businessTransaction(db,func(tx *gorm.DB)error{
		n++
		if err:=tx.Exec("UPDATE "+table+" SET quantity=99 WHERE id=1").Error;err!=nil{return err}
		return errors.New("insufficient_stock")
	})
	if err==nil||err.Error()!="insufficient_stock"||n!=1{t.Fatal("domain error retried",n,err)}
	if err=db.Raw("SELECT quantity FROM "+table+" WHERE id=1").Scan(&quantity).Error;err!=nil||quantity!=2{t.Fatal("domain rollback leaked a write",quantity,err)}

	ctx,cancel:=context.WithTimeout(context.Background(),100*time.Millisecond)
	defer cancel()
	err=businessTransaction(db.WithContext(ctx),func(tx *gorm.DB)error{
		return tx.Exec("SELECT SLEEP(2)").Error
	})
	if !errors.Is(err,context.DeadlineExceeded){t.Fatal("deadline not respected",err)}
}
