package vault

import "testing"

func TestLookupCityPostalCode(t *testing.T) {
	for _, test := range []struct{ province, city, want string }{
		{"北京市", "", "100000"}, {"上海", "市辖区", "200000"}, {"", "天津市", "300000"}, {"重庆市", "重庆", "400000"},
		{"浙江省", " 杭州市 ", "310000"}, {"江苏", "苏州", "215000"}, {"安徽省", "宿州市", "234000"},
		{"广西壮族自治区", "南宁市", "530000"}, {"新疆维吾尔自治区", "乌鲁木齐市", "830000"},
		{"内蒙古自治区", "呼和浩特", "010000"}, {"福建", "厦门", "361000"}, {"广东省", "深圳市", "518000"},
		{"四川省", "阿坝藏族羌族自治州", "624000"}, {"香港特别行政区", "", "999077"}, {"", "澳门特别行政区", "999078"},
		{"吉林省", "", ""}, {"浙江省", "未知市", ""}, {"", "", ""},
	} {
		if got := LookupCityPostalCode(test.province, test.city); got != test.want {
			t.Errorf("%s/%s: got %q, want %q", test.province, test.city, got, test.want)
		}
	}
}
