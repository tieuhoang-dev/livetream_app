package common

import (
	"livesteam_app/internal/models"
	"livesteam_app/internal/platform/shipping"
)

func ValidProductParcel(p models.ProductParcel) bool {
	return shipping.ValidParcelDimensions(p.WeightGrams, p.LengthCM, p.WidthCM, p.HeightCM)
}
