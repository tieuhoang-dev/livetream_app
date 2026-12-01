package config

import (
	"context"
	"database/sql"
	"errors"

	"gorm.io/driver/mysql"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// OpenReconciliationDB opens only the explicitly supplied database, without
// global DB state, migration, application startup or SQL/request logging.
// Reconcile itself enforces a READ ONLY transaction. Use SELECT-only
// credentials as an additional independent defense.
func OpenReconciliationDB(ctx context.Context,value string)(*gorm.DB,func(),error){
	dsn,err:=mysqlDSN(value)
	if err!=nil{return nil,nil,errors.New("invalid RECONCILE_DATABASE_URL")}
	pool,err:=sql.Open("mysql",dsn)
	if err!=nil{return nil,nil,errors.New("cannot open reconciliation database")}
	closeDB:=func(){pool.Close()}
	pool.SetMaxOpenConns(1)
	pool.SetMaxIdleConns(1)
	if err=pool.PingContext(ctx);err!=nil{closeDB();return nil,nil,errors.New("cannot connect to reconciliation database")}
	db,err:=gorm.Open(mysql.New(mysql.Config{Conn:pool,SkipInitializeWithVersion:true}),&gorm.Config{
		DisableAutomaticPing:true,
		Logger:logger.Default.LogMode(logger.Silent),
	})
	if err!=nil{closeDB();return nil,nil,errors.New("cannot initialize reconciliation database")}
	return db,closeDB,nil
}
