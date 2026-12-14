package common

import "math"

func ValidCoordinates(lat, lng float64) bool {
	return !math.IsNaN(lat) && !math.IsInf(lat, 0) &&
		!math.IsNaN(lng) && !math.IsInf(lng, 0) &&
		lat >= -90 && lat <= 90 &&
		lng >= -180 && lng <= 180
}

func DistanceMeters(lat1, lng1, lat2, lng2 float64) float64 {
	const radians = math.Pi / 180
	dlat, dlng := (lat2-lat1)*radians, (lng2-lng1)*radians
	a := math.Sin(dlat/2)*math.Sin(dlat/2) +
		math.Cos(lat1*radians)*math.Cos(lat2*radians)*math.Sin(dlng/2)*math.Sin(dlng/2)
	return 6371000 * 2 * math.Asin(math.Sqrt(math.Min(1, math.Max(0, a))))
}
