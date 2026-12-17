package handler

// SECRET_KEY 발급 응답(authMethod·longLived·credential)과 설정 오류 400

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newSecretKeyFixture SAML 오류 테스트의 fixture 를 SECRET_KEY Config·매핑으로 바꾼다 (CspRole 의 identifier 는 비운다)
func newSecretKeyFixture(t *testing.T, csp string, cfg map[string]string) *credFixture {
	t.Helper()
	f := newCredFixture(t, &credKeycloak{}, csp, "")
	require.NoError(t, f.db.Model(&model.CspIdpConfig{}).Where("id = ?", *f.role.CspIdpConfigID).
		Updates(map[string]interface{}{"auth_method": string(model.AuthMethodSecretKey)}).Error)
	var stored model.CspIdpConfig
	require.NoError(t, f.db.First(&stored, *f.role.CspIdpConfigID).Error)
	stored.Config = cfg
	require.NoError(t, f.db.Save(&stored).Error)
	require.NoError(t, f.db.Model(&model.CspRole{}).Where("id = ?", f.role.ID).
		Updates(map[string]interface{}{"idp_identifier": "", "iam_identifier": ""}).Error)
	require.NoError(t, f.db.Model(&model.RoleMasterCspRoleMapping{}).Where("csp_role_id = ?", f.role.ID).
		Update("auth_method", string(constants.AuthMethodSecretKey)).Error)
	return f
}

func issueSecretKey(t *testing.T, f *credFixture, csp string) (int, map[string]interface{}) {
	t.Helper()
	body := fmt.Sprintf(`{"workspaceId":"1","cspType":%q,"authMethod":"SECRET_KEY","region":"ap-northeast-2"}`, csp)
	r := httptest.NewRequest(http.MethodPost, "/api/workspaces/temporary-credentials", strings.NewReader(body))
	r.Header.Set(echo.HeaderContentType, echo.MIMEApplicationJSON)
	rec := httptest.NewRecorder()
	c := echo.New().NewContext(r, rec)
	c.Set("kcUserId", "kc-1")
	require.NoError(t, f.h.GetTemporaryCredentials(c))
	var out map[string]interface{}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out), rec.Body.String())
	return rec.Code, out
}

func TestIssueCredentials_SecretKeyResponse(t *testing.T) {
	t.Run("aws", func(t *testing.T) {
		f := newSecretKeyFixture(t, "aws", map[string]string{"access_key_id": "AK", "secret_access_key": "SK"})
		code, out := issueSecretKey(t, f, "aws")
		require.Equal(t, http.StatusOK, code, "%v", out)
		assert.Equal(t, "SECRET_KEY", out["authMethod"])
		assert.Equal(t, true, out["longLived"])
		assert.Equal(t, "AK", out["accessKeyId"], "하위 호환 필드는 그대로")
		assert.Equal(t, "SK", out["secretAccessKey"])
		assert.Equal(t, map[string]interface{}{"aws_access_key_id": "AK", "aws_secret_access_key": "SK"}, out["credential"])
		assert.Equal(t, "ap-northeast-2", out["region"])
		assert.NotContains(t, out, "expiration", "만료가 없는 장기 자격증명은 expiration 을 내보내지 않는다")
	})
	t.Run("azure", func(t *testing.T) {
		f := newSecretKeyFixture(t, "azure", map[string]string{"tenant_id": "t", "client_id": "c", "client_secret": "s", "subscription_id": "sub"})
		code, out := issueSecretKey(t, f, "azure")
		require.Equal(t, http.StatusOK, code, "%v", out)
		assert.NotContains(t, out, "accessKeyId", "키 쌍이 아닌 CSP 는 accessKeyId 를 채우지 않는다")
		assert.Equal(t, map[string]interface{}{"tenantId": "t", "clientId": "c", "clientSecret": "s", "subscriptionId": "sub"}, out["credential"])
		assert.NotContains(t, out, "expiration")
	})
}

// 필수 키가 없으면 400 invalid_request (이전에는 500)
func TestIssueCredentials_SecretKeyConfigInvalid(t *testing.T) {
	f := newSecretKeyFixture(t, "gcp", map[string]string{"access_key_id": "AK", "secret_access_key": "SK"})
	code, out := issueSecretKey(t, f, "gcp")
	assert.Equal(t, http.StatusBadRequest, code)
	assert.Equal(t, "invalid_request", out["errorCode"])
	assert.Contains(t, out["error"], "service_account_key_json")
}
