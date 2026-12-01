package models

import (
	"errors"
	"strings"
	"testing"

	sqlmysql "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"
	"gorm.io/gorm/clause"
)

func requireMySQLError(t *testing.T,err error,code uint16){
	t.Helper()
	var e *sqlmysql.MySQLError
	if !errors.As(err,&e)||e.Number!=code{t.Fatalf("expected MySQL error %d, got %v",code,err)}
}

func TestBusinessIntegrityMySQL(t *testing.T){
	db:=migrationTestDB(t)
	if err:=MigrateAll(db);err!=nil{t.Fatal(err)}
	must:=func(err error){t.Helper();if err!=nil{t.Fatal(err)}}
	p:=Product{ID:uuid.NewString(),SellerID:uuid.NewString(),Name:"fixture",StockQuantity:2}
	payment:=Payment{ID:uuid.NewString(),OrderID:uuid.NewString(),PaymentMethod:"manual",Status:"pending"}
	lp:=LivestreamProduct{ID:uuid.NewString(),LivestreamID:uuid.NewString(),ProductCode:p.ID,StockQuantity:1,Status:"active"}
	item:=OrderItem{ID:uuid.NewString(),OrderID:payment.OrderID,ProductID:p.ID,Quantity:1}
	must(db.Create(&p).Error);must(db.Create(&payment).Error);must(db.Create(&lp).Error);must(db.Create(&item).Error)

	// Simulate an upgrade from a clean legacy schema with ordinary indexes,
	// only on the random-prefix test tables. Do not mutate production schema.
	for _,rule:=range businessUniqueRules[:2]{
		must(db.Migrator().DropIndex(rule.model,rule.index))
	}
	liveTable,err:=businessTable(db,&LivestreamProduct{});must(err)
	must(db.Exec("CREATE INDEX idx_live_products_live_product ON ? (livestream_id,product_id)",clause.Table{Name:liveTable}).Error)
	for _,rule:=range businessCheckRules{
		table,err:=businessTable(db,rule.model);must(err)
		must(db.Exec("ALTER TABLE ? DROP CHECK ?",clause.Table{Name:table},clause.Column{Name:checkName(table,rule.suffix)}).Error)
	}
	must(MigrateAll(db))
	must(MigrateAll(db))
	if !db.Migrator().HasIndex(&LivestreamProduct{},"idx_live_products_live_product"){t.Fatal("legacy index unexpectedly removed")}

	t.Run("unique payment per order",func(t *testing.T){
		duplicate:=payment;duplicate.ID=uuid.NewString()
		requireMySQLError(t,db.Create(&duplicate).Error,1062)
		duplicate.OrderID=uuid.NewString()
		if err:=db.Create(&duplicate).Error;err!=nil{t.Fatal(err)}
	})
	t.Run("unique allocation per live and product",func(t *testing.T){
		duplicate:=lp;duplicate.ID=uuid.NewString()
		requireMySQLError(t,db.Create(&duplicate).Error,1062)
		duplicate.LivestreamID=uuid.NewString()
		if err:=db.Create(&duplicate).Error;err!=nil{t.Fatal(err)}
	})
	t.Run("catalog and live stock cannot be negative",func(t *testing.T){
		requireMySQLError(t,db.Model(&p).UpdateColumn("stock_quantity",-1).Error,3819)
		requireMySQLError(t,db.Model(&lp).UpdateColumn("stock_quantity",-1).Error,3819)
		bad:=p;bad.ID=uuid.NewString();bad.StockQuantity=-1
		requireMySQLError(t,db.Create(&bad).Error,3819)
		badLive:=lp;badLive.ID=uuid.NewString();badLive.LivestreamID=uuid.NewString();badLive.StockQuantity=-1
		requireMySQLError(t,db.Create(&badLive).Error,3819)
		var current Product
		if err:=db.First(&current,"id = ?",p.ID).Error;err!=nil||current.StockQuantity!=2{t.Fatal("failed update changed catalog stock",err)}
		var currentLive LivestreamProduct
		if err:=db.First(&currentLive,"id = ?",lp.ID).Error;err!=nil||currentLive.StockQuantity!=1{t.Fatal("failed update changed live stock",err)}
		if err:=db.Model(&current).UpdateColumn("stock_quantity",0).Error;err!=nil{t.Fatal(err)}
		if err:=db.Model(&currentLive).UpdateColumn("stock_quantity",0).Error;err!=nil{t.Fatal(err)}
	})
	t.Run("order quantity positive",func(t *testing.T){
		requireMySQLError(t,db.Model(&item).UpdateColumn("quantity",0).Error,3819)
		requireMySQLError(t,db.Model(&item).UpdateColumn("quantity",-1).Error,3819)
		bad:=item;bad.ID=uuid.NewString();bad.Quantity=0
		requireMySQLError(t,db.Create(&bad).Error,3819)
	})
	t.Run("financial checks reject direct invalid writes",func(t *testing.T){
		o:=Order{ID:uuid.NewString(),UserID:uuid.NewString(),Status:"pending"}
		must(db.Create(&o).Error)
		for _,tc:=range []struct{model any; column string; value any}{
			{&p,"price",-1},{&lp,"discount_price",-1},{&item,"price_at_purchase",-1},
			{&o,"total_amount",-1},{&o,"items_subtotal",-1},{&o,"shipping_fee",-1},
			{&payment,"amount",-1},{&o,"status","bogus"},{&payment,"status","bogus"},
			{&payment,"payment_method","fake-wallet"},
		}{requireMySQLError(t,db.Model(tc.model).UpdateColumn(tc.column,tc.value).Error,3819)}
		must(db.Model(&p).UpdateColumn("price",100).Error)
		must(db.Model(&lp).UpdateColumn("discount_price",150).Error)
		must(db.Model(&o).UpdateColumn("total_amount",0).Error)
		must(db.Model(&payment).UpdateColumn("payment_method","bank_transfer").Error)
	})
	t.Run("request key scoped to user",func(t *testing.T){
		key:=uuid.NewString()
		o:=Order{ID:uuid.NewString(),UserID:uuid.NewString(),RequestKey:&key,Status:"pending"}
		if err:=db.Create(&o).Error;err!=nil{t.Fatal(err)}
		next:=o;next.ID=uuid.NewString()
		requireMySQLError(t,db.Create(&next).Error,1062)
		next.UserID=uuid.NewString()
		if err:=db.Create(&next).Error;err!=nil{t.Fatal(err)}
		// Legacy no-key rows remain accepted in 4B-1.
		for i:=0;i<2;i++{o.ID=uuid.NewString();o.RequestKey=nil;if err:=db.Create(&o).Error;err!=nil{t.Fatal(err)}}
	})
	for _,idx:=range []struct{model any;name string}{
		{&OrderItem{},"idx_order_item_order_product"},{&OrderItem{},"idx_order_item_product"},{&Order{},"idx_order_live_status"},
	}{
		if !db.Migrator().HasIndex(idx.model,idx.name){t.Fatal("missing supporting index",idx.name)}
	}
}

func TestBusinessIntegrityLegacyPreflight(t *testing.T){
	for _,tc:=range []struct{
		name string
		model any
		ddl string
		rows []map[string]any
		want string
	}{
		{"duplicate payments",&Payment{},"id CHAR(36) PRIMARY KEY, order_id CHAR(36) NOT NULL",[]map[string]any{{"order_id":"same"},{"order_id":"same"}},"uq_payment_order"},
		{"duplicate live allocation",&LivestreamProduct{},"id CHAR(36) PRIMARY KEY, livestream_id CHAR(36) NOT NULL, product_id CHAR(36) NOT NULL, stock_quantity INT NOT NULL",[]map[string]any{{"livestream_id":"live","product_id":"p","stock_quantity":1},{"livestream_id":"live","product_id":"p","stock_quantity":2}},"uq_live_product"},
		{"negative archived stock",&Product{},"id CHAR(36) PRIMARY KEY, stock_quantity INT NOT NULL, deleted_at DATETIME NULL",[]map[string]any{{"stock_quantity":-1,"deleted_at":"2026-01-01 00:00:00"}},"stock_nonnegative"},
		{"negative live stock",&LivestreamProduct{},"id CHAR(36) PRIMARY KEY, livestream_id CHAR(36) NOT NULL, product_id CHAR(36) NOT NULL, stock_quantity INT NOT NULL",[]map[string]any{{"livestream_id":"live","product_id":"p","stock_quantity":-1}},"stock_nonnegative"},
		{"negative payment",&Payment{},"id CHAR(36) PRIMARY KEY, order_id CHAR(36) NOT NULL, amount DECIMAL(15,2) NOT NULL, status VARCHAR(50) NOT NULL, payment_method VARCHAR(50) NOT NULL",[]map[string]any{{"order_id":"same","amount":-1,"status":"pending","payment_method":"manual"}},"amount_nonnegative"},
		{"invalid payment state",&Payment{},"id CHAR(36) PRIMARY KEY, order_id CHAR(36) NOT NULL, amount DECIMAL(15,2) NOT NULL, status VARCHAR(50) NOT NULL, payment_method VARCHAR(50) NOT NULL",[]map[string]any{{"order_id":"same","amount":10,"status":"bogus","payment_method":"manual"}},"state_valid"},
		{"invalid payment method",&Payment{},"id CHAR(36) PRIMARY KEY, order_id CHAR(36) NOT NULL, amount DECIMAL(15,2) NOT NULL, status VARCHAR(50) NOT NULL, payment_method VARCHAR(50) NOT NULL",[]map[string]any{{"order_id":"same","amount":10,"status":"pending","payment_method":"fake"}},"method_valid"},
		{"zero item quantity",&OrderItem{},"id CHAR(36) PRIMARY KEY, quantity INT NOT NULL",[]map[string]any{{"quantity":0}},"quantity_positive"},
	}{
		t.Run(tc.name,func(t *testing.T){
			db:=migrationTestDB(t)
			table,err:=businessTable(db,tc.model);if err!=nil{t.Fatal(err)}
			if err=db.Exec("CREATE TABLE ? ("+tc.ddl+")",clause.Table{Name:table}).Error;err!=nil{t.Fatal(err)}
			for _,row:=range tc.rows{
				row["id"]=uuid.NewString()
				if err=db.Table(table).Create(row).Error;err!=nil{t.Fatal(err)}
			}
			err=MigrateAll(db)
			if err==nil||!strings.Contains(err.Error(),"business integrity preflight")||!strings.Contains(err.Error(),tc.want){t.Fatalf("expected preflight rejection for %s: %v",tc.want,err)}
			var count int64
			if err=db.Table(table).Count(&count).Error;err!=nil||count!=int64(len(tc.rows)){t.Fatal("preflight changed legacy rows",count,err)}
			for _,row:=range tc.rows{
				q:=db.Table(table).Where("id = ?",row["id"])
				for k,v:=range row{if k!="id"{q=q.Where(clause.Eq{Column:k,Value:v})}}
				if err=q.Count(&count).Error;err!=nil||count!=1{t.Fatal("preflight modified legacy values",err)}
			}
			if db.Migrator().HasTable(&User{}){t.Fatal("AutoMigrate ran despite invalid legacy data")}
		})
	}
}

func TestBusinessIntegrityRejectsConflictingMetadata(t *testing.T){
	db:=migrationTestDB(t)
	if err:=MigrateAll(db);err!=nil{t.Fatal(err)}
	table,err:=businessTable(db,&Payment{});if err!=nil{t.Fatal(err)}
	if err=db.Migrator().DropIndex(&Payment{},"uq_payment_order");err!=nil{t.Fatal(err)}
	if err=db.Exec("CREATE INDEX uq_payment_order ON ? (order_id)",clause.Table{Name:table}).Error;err!=nil{t.Fatal(err)}
	if err=MigrateAll(db);err==nil||!strings.Contains(err.Error(),"not the required full-column unique index"){t.Fatal("non-unique index accepted",err)}
	if err=db.Migrator().DropIndex(&Payment{},"uq_payment_order");err!=nil{t.Fatal(err)}
	if err=db.Migrator().CreateIndex(&Payment{},"uq_payment_order");err!=nil{t.Fatal(err)}
	productTable,err:=businessTable(db,&Product{});if err!=nil{t.Fatal(err)}
	name:=checkName(productTable,"stock_nonnegative")
	if err=db.Exec("ALTER TABLE ? ALTER CHECK ? NOT ENFORCED",clause.Table{Name:productTable},clause.Column{Name:name}).Error;err!=nil{t.Fatal(err)}
	if err=MigrateAll(db);err==nil||!strings.Contains(err.Error(),"not the required enforced check"){t.Fatal("unenforced check accepted",err)}
}


func TestFinancialCheckMetadataNormalization(t *testing.T){
	want:="status IN ('pending','paid')"
	if normalizeCheck("((status in (_utf8mb4'pending',_utf8mb4'paid')))")!=normalizeCheck(want){t.Fatal("MySQL metadata not recognized")}
	for _,bad:=range []string{"status IN ('pending ','paid')","status IN ('PENDING','paid')","status IN ('pending','refunded')"}{
		if normalizeCheck(bad)==normalizeCheck(want){t.Fatal("different literal accepted",bad)}
	}
}

func TestFinancialCheckEscapedMetadata(t *testing.T){
	want:="status IN ('pending','paid','cancelled','refunded')"
	for _,actual:=range []string{
		"((status in (_utf8mb4'pending',_utf8mb4'paid',_utf8mb4'cancelled',_utf8mb4'refunded')))",
		"((status in (_utf8mb4\\'pending\\',_utf8mb4\\'paid\\',_utf8mb4\\'cancelled\\',_utf8mb4\\'refunded\\')))",
		"status IN ('paid','pending','refunded','cancelled')",
	}{
		if !sameBusinessCheck(actual,want){t.Fatal("valid metadata rejected",actual)}
	}
	for _,actual:=range []string{
		"status IN ('pending','paid','cancelled','refunded','fake')",
		"status IN ('pending','paid','cancelled','fake')",
		"status IN ('PENDING','paid','cancelled','refunded')",
		"status IN ('pending ','paid','cancelled','refunded')",
		"payment_method IN ('pending','paid','cancelled','refunded')",
		"status IN ('pending','paid','cancelled','refunded') OR 1=1",
		"status IN ('pending','paid','cancelled','refunded\\')",
	}{
		if sameBusinessCheck(actual,want){t.Fatal("wrong metadata accepted",actual)}
	}
	method:="payment_method IN ('cod','bank_transfer','manual')"
	if !sameBusinessCheck("((payment_method in (_utf8mb4\\'cod\\', _utf8mb4\\'bank_transfer\\', _utf8mb4\\'manual\\')))",method){t.Fatal("escaped method metadata rejected")}
}
