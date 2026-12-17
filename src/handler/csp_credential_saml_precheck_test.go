package handler

// gcp·tencent SAML 발급 사전 체크의 상태 코드: saml_client_id 없음·Keycloak 클라이언트 없음 400, 확인 실패 500 (STS 전)

import (
	"net/http"
	"testing"

	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIssueCredentials_SAMLPrecheck_GcpTencent(t *testing.T) {
	cases := []struct {
		name, clientID string
		kc             credKeycloak
		status         int
		msg            string
	}{
		{"saml_client_id 없음", "", credKeycloak{}, 400, "saml_client_id 미등록"},
		{"Keycloak 클라이언트 없음", credTestClient, credKeycloak{clients: "[]"}, 400, "SAML 클라이언트 '" + credTestClient + "' 없음"},
		{"Keycloak 확인 실패", credTestClient, credKeycloak{checkAuth: 401}, 500, "Keycloak admin 로그인 실패"},
	}
	for _, csp := range []string{"gcp", "tencent"} {
		for _, tc := range cases {
			t.Run(csp+"/"+tc.name, func(t *testing.T) {
				kc := tc.kc
				f := newCredFixture(t, &kc, csp, tc.clientID)
				if csp == "tencent" {
					// 장기 키 요구가 남아 있는 버전에서도 사전 체크까지 가게 한다 (키를 쓰지 않는 버전에서는 무시된다)
					require.NoError(t, f.db.Model(&model.CspIdpConfig{}).Where("id = ?", *f.role.CspIdpConfigID).
						Update("config", `{"secret_id":"id","secret_key":"key"}`).Error)
				}
				status, body := f.issue(t, csp, "")
				assert.Equal(t, tc.status, status, "%v", body)
				assert.Contains(t, body["error"], tc.msg)
				if tc.status == http.StatusBadRequest {
					assert.Equal(t, "invalid_request", body["errorCode"])
				} else {
					assert.Empty(t, body["errorCode"])
				}
				_, exchanges := kc.counts()
				assert.Zero(t, exchanges, "확인에서 멈추면 assertion 을 받지 않는다")
			})
		}
	}
}
