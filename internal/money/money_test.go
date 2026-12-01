package money

import (
	"math"
	"testing"
)
func TestMoneyConversion(t *testing.T){
	for _,tc:=range []struct{v float64; limit,want int64}{
		{0,MaxUnit,0},{0.01,MaxUnit,1},{0.29,MaxUnit,29},{99999999.99,MaxUnit,MaxUnit},
		{999999999999.99,MaxOrder,MaxOrder-1},{1e12,MaxOrder,MaxOrder},
	}{
		got,err:=FromFloat(tc.v,tc.limit)
		if err!=nil||got!=tc.want||Float(got)!=tc.v{t.Fatalf("value %v got %d err %v",tc.v,got,err)}
	}
	for _,v:=range []float64{-0.01,0.001,100.001,100.005,99999999.991,1e8,math.NaN(),math.Inf(1),math.Inf(-1)}{
		if _,err:=FromFloat(v,MaxUnit);err==nil{t.Fatalf("invalid unit accepted: %v",v)}
	}
	if _,err:=FromFloat(1e12+0.01,MaxOrder);err==nil{t.Fatal("over limit accepted")}
}
func TestMoneyArithmetic(t *testing.T){
	if n,err:=Multiply(15000003,2,MaxOrder);err!=nil||n!=30000006{t.Fatal(n,err)}
	if n,err:=Add(30000006,2500000,MaxOrder);err!=nil||n!=32500006{t.Fatal(n,err)}
	if n,err:=Add(MaxOrder-1,1,MaxOrder);err!=nil||n!=MaxOrder{t.Fatal(n,err)}
	for _,pair:=range [][2]int64{{MaxOrder,1},{math.MaxInt64,math.MaxInt64},{-1,1},{1,-1}}{
		if _,err:=Add(pair[0],pair[1],MaxOrder);err==nil{t.Fatal("invalid sum accepted",pair)}
	}
	for _,pair:=range [][2]int64{{MaxOrder,2},{math.MaxInt64,math.MaxInt64},{-1,1},{1,0},{1,-1}}{
		if _,err:=Multiply(pair[0],pair[1],MaxOrder);err==nil{t.Fatal("invalid product accepted",pair)}
	}
	if n,err:=FromWholeVND(1e12);err!=nil||n!=MaxOrder{t.Fatal(n,err)}
	for _,v:=range []int64{-1,1e12+1,math.MaxInt64}{
		if _,err:=FromWholeVND(v);err==nil{t.Fatal("invalid carrier amount accepted",v)}
	}
	if WholeVNDUp(10001)!=101||WholeVNDUp(10000)!=100||WholeVNDUp(0)!=0{t.Fatal("wrong carrier rounding")}
}
