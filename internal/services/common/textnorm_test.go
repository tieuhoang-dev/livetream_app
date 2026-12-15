package common

import "testing"

func TestAreaKeyMatchesProviderSpellings(t *testing.T) {
	for _, tc := range []struct{ a, b string }{
		{"Phường 01", "Phường 1"},
		{"Quận 03", "District 3"},
		{"Phường 1", "Ward 1"},
		{"TP. Thủ Đức", "Thành phố Thủ Đức"},
		{"TX. Sơn Tây", "Thị xã Sơn Tây"},
		{"Huyện Đông Anh", "Đông Anh"},
	} {
		if AreaKey(tc.a) != AreaKey(tc.b) {
			t.Errorf("%q (%s) should match %q (%s)", tc.a, AreaKey(tc.a), tc.b, AreaKey(tc.b))
		}
	}
	for _, tc := range []struct{ a, b string }{
		{"Quận 1", "Quận 10"},
		{"Phường 10", "Phường 1"},
		{"Phường 100", "Phường 1"},
	} {
		if AreaKey(tc.a) == AreaKey(tc.b) {
			t.Errorf("%q must not match %q", tc.a, tc.b)
		}
	}
}

func TestProvinceKeyMatchesProviderSpellings(t *testing.T) {
	for _, tc := range []struct{ a, b string }{
		{"Thành phố Hà Nội", "Hà Nội"},
		{"TP. Hồ Chí Minh", "Hồ Chí Minh"},
		{"Ho Chi Minh City", "Hồ Chí Minh"},
		{"Tỉnh Đắk Lắk", "Dak Lak Province"},
	} {
		if ProvinceKey(tc.a) != ProvinceKey(tc.b) {
			t.Errorf("%q (%s) should match %q (%s)", tc.a, ProvinceKey(tc.a), tc.b, ProvinceKey(tc.b))
		}
	}
}
