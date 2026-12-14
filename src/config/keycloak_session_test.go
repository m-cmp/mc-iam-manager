package config

import "testing"

func TestSsoSessionIdleTimeoutSec(t *testing.T) {
	for _, tc := range []struct {
		name, access, idle string
		want               int
		explicit           bool
	}{
		{"기본값", "", "", 3600, false},
		{"access 수명이 길면 2배", "3600", "", 7200, false},
		{"기본값은 SSO Session Max 기본값을 넘지 않음", "30000", "", 36000, false},
		{"직접 지정", "", "7200", 7200, true},
		{"access 수명과 같아도 지정한 값을 쓴다", "", "1800", 1800, true},
		{"숫자가 아니면 기본값", "", "1h", 3600, false},
		{"300 미만이면 기본값", "", "299", 3600, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("MC_IAM_MANAGER_ACCESS_TOKEN_LIFESPAN", tc.access)
			t.Setenv("MC_IAM_MANAGER_SSO_SESSION_IDLE_TIMEOUT", tc.idle)
			got, explicit := SsoSessionIdleTimeoutSec()
			if got != tc.want || explicit != tc.explicit {
				t.Fatalf("got (%d, %v), want (%d, %v)", got, explicit, tc.want, tc.explicit)
			}
		})
	}
}
