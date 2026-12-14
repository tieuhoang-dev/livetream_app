package common

import (
	"errors"
	"math"

	"gorm.io/gorm"
)

const RemovedLivestreamProductStatus = "removed"
const ClosedLivestreamProductStatus = "closed"

func LookupError(err error, missing string) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return errors.New(missing)
	}
	return err
}

func MoneyCents(value float64) (int64, error) {
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 1e12 {
		return 0, errors.New("invalid_price")
	}
	return int64(math.Round(value * 100)), nil
}
