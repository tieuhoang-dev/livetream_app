// Package money implements bounded fixed-point VND arithmetic at the
// existing DECIMAL(...,2) storage/API boundary.
package money

import (
	"errors"
	"math"
)

const (
	Scale int64 = 100
	MaxUnit int64 = 9999999999 // DECIMAL(10,2)
	MaxOrder int64 = 100000000000000 // retain existing 1e12 VND policy
)

var ErrInvalid = errors.New("invalid_price")

// FromFloat validates the canonical two-decimal representation of an
// existing float64 DTO/SQL value. It does not silently round fractional cents.
// The float64 boundary cannot distinguish raw JSON digits already lost by
// decoding; calculations after conversion use integers only.
func FromFloat(v float64, limit int64) (int64,error) {
	if limit<0 || limit>MaxOrder || math.IsNaN(v)||math.IsInf(v,0)||v<0||v>Float(limit){return 0,ErrInvalid}
	n:=int64(math.Round(v*float64(Scale)))
	if n<0||n>limit||Float(n)!=v{return 0,ErrInvalid}
	return n,nil
}
func Float(n int64)float64{return float64(n)/float64(Scale)}
func Add(a,b,limit int64)(int64,error){
	if limit<0||limit>MaxOrder||a<0||b<0||b>limit||a>limit-b{return 0,ErrInvalid}
	return a+b,nil
}
func Multiply(unit,quantity,limit int64)(int64,error){
	if limit<0||limit>MaxOrder||unit<0||quantity<=0||unit>limit/quantity{return 0,ErrInvalid}
	return unit*quantity,nil
}
func FromWholeVND(v int64)(int64,error){
	if v<0||v>MaxOrder/Scale{return 0,ErrInvalid}
	return v*Scale,nil
}
// WholeVNDUp converts an already validated amount for integer-only carrier
// declared/COD values, preserving the existing round-up policy.
func WholeVNDUp(n int64)int64{return (n+Scale-1)/Scale}
