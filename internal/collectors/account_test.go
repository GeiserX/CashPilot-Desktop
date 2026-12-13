package collectors

import "testing"

func TestAccountSelectorMatchesCollectors(t *testing.T) {
	for slug := range collectorDispatch {
		_, pool := PoolAddressHash(slug, nil)
		if !pool && slug != "storj" && slug != "anyone-protocol" && len(accountFields[slug]) == 0 {
			t.Errorf("missing account selector for %s", slug)
		}
	}
	for _, tc := range []struct {
		slug string
		a, b map[string]string
		same bool
	}{
		{"honeygain", map[string]string{"HONEYGAIN_EMAIL": "a", "HONEYGAIN_PASSWORD": "before"}, map[string]string{"HONEYGAIN_EMAIL": "a", "HONEYGAIN_PASSWORD": "after"}, true},
		{"proxyrack", map[string]string{"API_KEY": "a", "UUID": "device1"}, map[string]string{"PROXYRACK_API_KEY": "a", "UUID": "device2"}, true},
		{"grass", map[string]string{"GRASS_ACCESS_TOKEN": "a"}, map[string]string{"access_token": "b"}, false},
		{"storj", map[string]string{"STORJ_API_URL": "https://a/, https://b"}, map[string]string{"api_url": "https://b,https://a"}, true},
		{"storj", map[string]string{"STORJ_API_URL": "http://localhost:14002"}, map[string]string{"STORJ_API_URL": "http://localhost:14002,/"}, true},
		{"storj", map[string]string{"STORJ_API_URL": ","}, map[string]string{}, true},
		{"anyone-protocol", map[string]string{"ANYONE_FINGERPRINTS": "B, A"}, map[string]string{"fingerprints": "A,B"}, true},
		{"anyone-protocol", map[string]string{"ANYONE_FINGERPRINTS": "A"}, map[string]string{"fingerprints": "B"}, false},
		{"unmineable", map[string]string{unMineableAddressKey: "addr", unMineableCoinKey: "BTC"}, map[string]string{unMineableAddressKey: "addr", unMineableCoinKey: "XMR"}, false},
	} {
		a, b := accountSelector(tc.slug, tc.a), accountSelector(tc.slug, tc.b)
		if a == "" || b == "" || (a == b) != tc.same {
			t.Errorf("%s same identity, want %t", tc.slug, tc.same)
		}
	}
}
