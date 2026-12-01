package services

import (
	"context"
	"errors"
	"fmt"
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

func businessLockFixture(t *testing.T) (*gorm.DB, string) {
	t.Helper()
	dsn := os.Getenv("TEST_MYSQL_DSN")
	if dsn == "" { t.Skip("set TEST_MYSQL_DSN for real InnoDB lock tests") }
	db, err := gorm.Open(mysql.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil { t.Fatal(err) }
	pool, err := db.DB()
	if err != nil { t.Fatal(err) }
	pool.SetMaxOpenConns(4)
	t.Cleanup(func(){ pool.Close() })
	table := "lock_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if err := db.Exec("CREATE TABLE "+table+" (id INT PRIMARY KEY, quantity INT NOT NULL) ENGINE=InnoDB").Error; err != nil { t.Fatal(err) }
	t.Cleanup(func(){
		ctx,cancel:=context.WithTimeout(context.Background(),5*time.Second);defer cancel()
		if err:=db.WithContext(ctx).Exec("DROP TABLE "+table).Error;err!=nil{t.Error(err)}
	})
	if err := db.Exec("INSERT INTO "+table+" VALUES (1,0),(2,0)").Error; err != nil { t.Fatal(err) }
	return db,table
}
func lockTestIncrement(tx *gorm.DB, table string, id int) error {
	return tx.Exec("UPDATE "+table+" SET quantity=quantity+1 WHERE id=?",id).Error
}
func lockTestCode(err error, code uint16) bool {
	var e *driver.MySQLError
	return errors.As(err,&e)&&e.Number==code
}
func assertLockQuantities(t *testing.T,db *gorm.DB,table string,want int){
	t.Helper()
	var rows []int
	if err:=db.Raw("SELECT quantity FROM "+table+" ORDER BY id").Scan(&rows).Error;err!=nil||len(rows)!=2||rows[0]!=want||rows[1]!=want{t.Fatalf("expected both quantities %d, got %v (%v)",want,rows,err)}
}

func TestBusinessRealMySQLDeadlock(t *testing.T) {
	db,table:=businessLockFixture(t)
	ctx,cancel:=context.WithTimeout(context.Background(),7*time.Second);defer cancel()
	ready:=make(chan struct{},2)
	start:=make(chan struct{})
	type result struct{ attempts, deadlocks int; err error }
	results:=make(chan result,2)
	worker:=func(first,second int){
		var out result
		out.err=businessTransaction(db.WithContext(ctx),func(tx *gorm.DB)error{
			out.attempts++
			if err:=lockTestIncrement(tx,table,first);err!=nil{return err}
			if out.attempts==1{
				ready<-struct{}{}
				select{case <-start:case <-ctx.Done():return ctx.Err()}
			}
			err:=lockTestIncrement(tx,table,second)
			if lockTestCode(err,1213){out.deadlocks++}
			return err
		})
		results<-out
	}
	go worker(1,2);go worker(2,1)
	// Both first writes hold exclusive locks before either second write.
	for i:=0;i<2;i++{
		select{
		case <-ready:
		case <-ctx.Done():
			close(start)
			<-results;<-results
			t.Fatal("workers did not acquire first locks")
		}
	}
	close(start)
	a,b:=<-results,<-results
	if a.err!=nil||b.err!=nil||a.deadlocks+b.deadlocks!=1||a.attempts+b.attempts!=3{
		t.Fatalf("expected one server deadlock and one retry: %+v / %+v",a,b)
	}
	assertLockQuantities(t,db,table,2)
	t.Log("MySQL 1213 observed; both logical transactions committed exactly once")
}

func TestBusinessRealMySQLLockTimeout(t *testing.T){
	db,table:=businessLockFixture(t)
	ctx,cancel:=context.WithTimeout(context.Background(),7*time.Second);defer cancel()
	holder:=db.WithContext(ctx).Begin()
	if holder.Error!=nil{t.Fatal(holder.Error)}
	defer holder.Rollback()
	// Holder changes row 2 but will roll back, not contribute to final count.
	if err:=lockTestIncrement(holder,table,2);err!=nil{t.Fatal(err)}
	attempts,timeouts:=0,0
	err:=db.WithContext(ctx).Connection(func(conn *gorm.DB)error{
		var previous int
		if err:=conn.Raw("SELECT @@SESSION.innodb_lock_wait_timeout").Scan(&previous).Error;err!=nil{return err}
		if err:=conn.Exec("SET SESSION innodb_lock_wait_timeout = 1").Error;err!=nil{return err}
		defer func(){
			resetCtx,stop:=context.WithTimeout(context.Background(),2*time.Second);defer stop()
			if err:=conn.WithContext(resetCtx).Exec(fmt.Sprintf("SET SESSION innodb_lock_wait_timeout = %d",previous)).Error;err!=nil{t.Error(err)}
		}()
		return businessTransaction(conn,func(tx *gorm.DB)error{
			attempts++
			if err:=lockTestIncrement(tx,table,1);err!=nil{return err}
			err:=lockTestIncrement(tx,table,2)
			if lockTestCode(err,1205){
				timeouts++
				// Release the competing lock; businessAttempt must still
				// explicitly roll back its own earlier row-1 write.
				if e:=holder.Rollback().Error;e!=nil{return e}
			}
			return err
		})
	})
	if err!=nil||attempts!=2||timeouts!=1{t.Fatalf("expected one MySQL 1205 and one retry: attempts=%d timeouts=%d err=%v",attempts,timeouts,err)}
	assertLockQuantities(t,db,table,1)
	t.Log("MySQL 1205 observed; earlier write rolled back before retry")
}
