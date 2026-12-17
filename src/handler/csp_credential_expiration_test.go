package handler

// 발급 응답 JSON 의 expiration: OIDC·SAML 은 실제 만료 시각, 만료가 없는 SECRET_KEY 는 키 자체가 없다

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// respondJSON 핸들러와 같은 방식(c.JSON)으로 응답을 직렬화해 키 맵으로 돌려준다
func respondJSON(t *testing.T, resp *model.CspCredentialResponse) map[string]interface{} {
	t.Helper()
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/", nil), rec)
	require.NoError(t, c.JSON(http.StatusOK, resp))
	var out map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	return out
}

func TestCredentialResponse_Expiration(t *testing.T) {
	exp := time.Date(2026, 12, 17, 3, 16, 18, 0, time.UTC)
	t.Run("OIDC 는 expiration 을 그대로", func(t *testing.T) {
		out := respondJSON(t, &model.CspCredentialResponse{CspType: "aws", AccessKeyId: "AK", Expiration: exp, AuthMethod: "OIDC"})
		assert.Equal(t, "2026-12-17T03:16:18Z", out["expiration"])
		assert.Equal(t, false, out["longLived"])
	})
	t.Run("SAML 도 expiration 을 그대로", func(t *testing.T) {
		out := respondJSON(t, &model.CspCredentialResponse{CspType: "gcp", AccessToken: "tok", Expiration: exp, AuthMethod: "SAML"})
		assert.Equal(t, "2026-12-17T03:16:18Z", out["expiration"])
	})
	t.Run("SECRET_KEY 는 expiration 키가 없다", func(t *testing.T) {
		out := respondJSON(t, &model.CspCredentialResponse{CspType: "nhn", AuthMethod: "SECRET_KEY", LongLived: true,
			Credential: map[string]string{"Username": "u"}})
		assert.NotContains(t, out, "expiration", "zero time(0001-01-01T00:00:00Z)을 내보내지 않는다")
		assert.Equal(t, true, out["longLived"])
	})
	t.Run("zero 값이 아닌 UTC 이외 시간대도 그대로", func(t *testing.T) {
		kst := time.FixedZone("KST", 9*3600)
		out := respondJSON(t, &model.CspCredentialResponse{CspType: "tencent", Expiration: exp.In(kst), AuthMethod: "OIDC"})
		assert.Equal(t, "2026-12-17T12:16:18+09:00", out["expiration"])
	})
}
