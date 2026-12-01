package models

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Keep the policy explicit. Only internal, constant identifiers and predicates
// are used. NamingStrategy is respected so isolated migration tests use their
// own tables and schema-wide CHECK names.
type uniqueBusinessRule struct {
	model any
	index string
	columns []string
}
type checkBusinessRule struct {
	model any
	suffix, expression, violation string
}
var businessUniqueRules = []uniqueBusinessRule{
	{&Payment{}, "uq_payment_order", []string{"order_id"}},
	{&LivestreamProduct{}, "uq_live_product", []string{"livestream_id","product_id"}},
	{&Order{}, "idx_order_request", []string{"user_id","request_key"}},
}
var businessCheckRules = []checkBusinessRule{
	{&Product{}, "stock_nonnegative", "stock_quantity >= 0", "stock_quantity IS NULL OR stock_quantity < 0"},
	{&LivestreamProduct{}, "stock_nonnegative", "stock_quantity >= 0", "stock_quantity IS NULL OR stock_quantity < 0"},
	{&OrderItem{}, "quantity_positive", "quantity > 0", "quantity IS NULL OR quantity <= 0"},
	{&Product{}, "price_nonnegative", "price >= 0", "price IS NULL OR price < 0"},
	{&LivestreamProduct{}, "live_price_nonnegative", "discount_price >= 0", "discount_price IS NULL OR discount_price < 0"},
	{&OrderItem{}, "price_nonnegative", "price_at_purchase >= 0", "price_at_purchase IS NULL OR price_at_purchase < 0"},
	{&Order{}, "total_nonnegative", "total_amount >= 0", "total_amount IS NULL OR total_amount < 0"},
	{&Order{}, "subtotal_nonnegative", "items_subtotal >= 0", "items_subtotal < 0"},
	{&Order{}, "shipping_nonnegative", "shipping_fee >= 0", "shipping_fee < 0"},
	{&Payment{}, "amount_nonnegative", "amount >= 0", "amount IS NULL OR amount < 0"},
	{&Order{}, "state_valid", "status IN ('pending','paid','cancelled','refunded')", "status IS NULL OR NOT (status IN ('pending','paid','cancelled','refunded'))"},
	{&Payment{}, "state_valid", "status IN ('pending','paid','cancelled','refunded')", "status IS NULL OR NOT (status IN ('pending','paid','cancelled','refunded'))"},
	{&Payment{}, "method_valid", "payment_method IN ('cod','bank_transfer','manual')", "payment_method IS NULL OR NOT (payment_method IN ('cod','bank_transfer','manual'))"},
}

func businessTable(db *gorm.DB,model any)(string,error){
	stmt:=&gorm.Statement{DB:db}
	if err:=stmt.Parse(model);err!=nil{return "",err}
	return stmt.Table,nil
}

// A new index uses a new name rather than relying on AutoMigrate to change
// an existing non-unique index into a unique one. Refuse a same-name index
// with different columns, a prefix length, or NON_UNIQUE=1.
func verifyBusinessUnique(db *gorm.DB,table string,rule uniqueBusinessRule)(bool,error){
	var rows []struct{
		ColumnName string
		NonUnique int
		SubPart *int
	}
	err:=db.Raw(`SELECT COLUMN_NAME AS column_name, NON_UNIQUE AS non_unique, SUB_PART AS sub_part
		FROM information_schema.STATISTICS
		WHERE TABLE_SCHEMA=DATABASE() AND TABLE_NAME=? AND INDEX_NAME=?
		ORDER BY SEQ_IN_INDEX`,table,rule.index).Scan(&rows).Error
	if err!=nil{return false,err}
	if len(rows)==0{return false,nil}
	if len(rows)!=len(rule.columns){return false,fmt.Errorf("%s.%s has unexpected index columns",table,rule.index)}
	for i,row:=range rows{
		if row.ColumnName!=rule.columns[i]||row.NonUnique!=0||row.SubPart!=nil{
			return false,fmt.Errorf("%s.%s is not the required full-column unique index",table,rule.index)
		}
	}
	return true,nil
}

func checkName(table,suffix string)string{return "ck_"+table+"_"+suffix}
func normalizeCheck(s string)string{
	// MySQL inserts character-set introducers on literals. Remove only
	// known introducers outside quoted strings and preserve literal content.
	var out strings.Builder
	quoted:=false
	for i:=0;i<len(s);i++{
		ch:=s[i]
		if ch=='\''{quoted=!quoted;out.WriteByte(ch);continue}
		if quoted{out.WriteByte(ch);continue}
		matched:=false
		for _,prefix:=range []string{"_utf8mb4","_utf8mb3","_utf8","_latin1","_ascii"}{
			if strings.HasPrefix(s[i:],prefix+"'"){i+=len(prefix)-1;matched=true;break}
		}
		if matched{continue}
		switch ch{case ' ','\t','\r','\n',96,'(',')':continue}
		if ch>='A'&&ch<='Z'{ch+='a'-'A'}
		out.WriteByte(ch)
	}
	return out.String()
}
// MySQL's INFORMATION_SCHEMA can render SQL literal delimiters escaped
// (e.g. _utf8mb4\'pending\'), unlike the original CREATE/ALTER statement.
// Parse only the simple IN grammar used by the financial rules. Do not
// remove backslashes or whitespace from arbitrary literal contents.
var financialInClause = regexp.MustCompile("(?i)^\\s*\\(*\\s*(`?[a-z_]+`?)\\s+in\\s*\\(([^()]*)\\)\\s*\\)*\\s*$")
var financialInValue = regexp.MustCompile("^\\s*(?:(?i:_utf8mb4|_utf8mb3|_utf8|_latin1|_ascii)\\s*)?(\\\\?')([a-z_]+)(\\\\?')\\s*$")

func parseFinancialIn(s string)(string,[]string,bool){
	m:=financialInClause.FindStringSubmatch(s)
	if m==nil{return "",nil,false}
	column:=strings.ToLower(strings.Trim(m[1],string(rune(96))))
	values:=strings.Split(m[2],",")
	out:=make([]string,0,len(values))
	for _,value:=range values{
		token:=financialInValue.FindStringSubmatch(value)
		if token==nil||token[1]!=token[3]{return "",nil,false}
		out=append(out,token[2])
	}
	sort.Strings(out)
	return column,out,true
}
func sameBusinessCheck(actual,expected string)bool{
	// Financial allowlists must contain the exact expected column and set
	// of literal values. No fallback to a permissive string comparison.
	if ec,ev,ok:=parseFinancialIn(expected);ok{
		ac,av,valid:=parseFinancialIn(actual)
		return valid&&ac==ec&&strings.Join(av,",")==strings.Join(ev,",")
	}
	return normalizeCheck(actual)==normalizeCheck(expected)
}

func verifyBusinessCheck(db *gorm.DB,table string,rule checkBusinessRule)(bool,error){
	name:=checkName(table,rule.suffix)
	var rows []struct{ Enforced, CheckClause string }
	err:=db.Raw(`SELECT t.ENFORCED AS enforced, c.CHECK_CLAUSE AS check_clause
		FROM information_schema.TABLE_CONSTRAINTS t
		JOIN information_schema.CHECK_CONSTRAINTS c
		ON c.CONSTRAINT_SCHEMA=t.CONSTRAINT_SCHEMA AND c.CONSTRAINT_NAME=t.CONSTRAINT_NAME
		WHERE t.TABLE_SCHEMA=DATABASE() AND t.TABLE_NAME=?
		AND t.CONSTRAINT_TYPE='CHECK' AND t.CONSTRAINT_NAME=?`,table,name).Scan(&rows).Error
	if err!=nil{return false,err}
	if len(rows)==0{return false,nil}
	if len(rows)!=1{
		return false,fmt.Errorf("%s.%s is not the required enforced check: metadata rows=%d",table,name,len(rows))
	}
	if rows[0].Enforced!="YES"||!sameBusinessCheck(rows[0].CheckClause,rule.expression){
		return false,fmt.Errorf("%s.%s is not the required enforced check: enforced=%q actual=%q expected=%q",table,name,rows[0].Enforced,rows[0].CheckClause,rule.expression)
	}
	return true,nil
}

// Before adding a new rule inspect legacy rows (including soft-deleted
// products). Never repair or delete offending records automatically. DDL
// itself validates again and is the final protection if writes race the scan.
func preflightBusinessIntegrity(db *gorm.DB)error{
	for _,rule:=range businessUniqueRules{
		if !db.Migrator().HasTable(rule.model){continue}
		table,err:=businessTable(db,rule.model);if err!=nil{return err}
		exists,err:=verifyBusinessUnique(db,table,rule);if err!=nil{return err}
		if exists{continue}
		missing:=false
		for _,col:=range rule.columns{
			if !db.Migrator().HasColumn(rule.model,col){
				// Legacy orders may predate the optional request key; AutoMigrate
				// introduces it as NULL, which does not collide in MySQL.
				if rule.index=="idx_order_request"&&col=="request_key"{missing=true;continue}
				return fmt.Errorf("%s missing required column %s",table,col)
			}
		}
		if missing{continue}
		q:=db.Table(table).Select(strings.Join(rule.columns,", ")).Group(strings.Join(rule.columns,", ")).Having("COUNT(*) > 1")
		for _,col:=range rule.columns{q=q.Where(col+" IS NOT NULL")}
		var groups int64
		if err=db.Table("(?) AS duplicates",q).Count(&groups).Error;err!=nil{return err}
		if groups>0{return fmt.Errorf("%s: %d duplicate key group(s) for %s; reconcile manually before restarting",table,groups,rule.index)}
	}
	for _,rule:=range businessCheckRules{
		if !db.Migrator().HasTable(rule.model){continue}
		table,err:=businessTable(db,rule.model);if err!=nil{return err}
		exists,err:=verifyBusinessCheck(db,table,rule);if err!=nil{return err}
		if exists{continue}
		if rule.suffix=="subtotal_nonnegative"&&!db.Migrator().HasColumn(rule.model,"items_subtotal"){continue}
		if rule.suffix=="shipping_nonnegative"&&!db.Migrator().HasColumn(rule.model,"shipping_fee"){continue}
		var count int64
		if err=db.Table(table).Where(rule.violation).Count(&count).Error;err!=nil{return err}
		if count>0{return fmt.Errorf("%s: %d invalid row(s) for %s; reconcile manually before restarting",table,count,rule.suffix)}
	}
	return nil
}

// MySQL 8.0.16+ with enforced CHECK support is required. AutoMigrate handles
// the unique/index tags; verify the real SQL metadata instead of assuming it
// succeeded. CHECK is installed separately with a schema-unique name derived
// from the physical table (important for prefixed migration fixtures).
func ensureBusinessIntegrity(db *gorm.DB)error{
	for _,rule:=range businessUniqueRules{
		table,err:=businessTable(db,rule.model);if err!=nil{return err}
		ok,err:=verifyBusinessUnique(db,table,rule);if err!=nil{return err}
		if !ok{return fmt.Errorf("%s.%s missing after AutoMigrate",table,rule.index)}
	}
	for _,rule:=range businessCheckRules{
		table,err:=businessTable(db,rule.model);if err!=nil{return err}
		ok,err:=verifyBusinessCheck(db,table,rule);if err!=nil{return err}
		if ok{continue}
		name:=checkName(table,rule.suffix)
		if len(name)>64{return fmt.Errorf("check constraint name too long: %s",name)}
		if err=db.Exec("ALTER TABLE ? ADD CONSTRAINT ? CHECK ("+rule.expression+") ENFORCED",clause.Table{Name:table},clause.Column{Name:name}).Error;err!=nil{return err}
		ok,err=verifyBusinessCheck(db,table,rule);if err!=nil{return err}
		if !ok{return fmt.Errorf("%s.%s missing after migration",table,name)}
	}
	return nil
}
