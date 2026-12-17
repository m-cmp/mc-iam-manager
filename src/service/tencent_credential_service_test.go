package service

// Tencent 임시자격증명: 장기 API 키(secret_id/secret_key) 없이 STS 를 부른다.
//   - 발급 경로: IdP Config 에 키가 없어도(있어도) STS 호출까지 간다
//   - STS 요청: Authorization 은 리터럴 "SKIP", 서명·키 없음

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	tencentOidcIdpArn = "qcs::cam::uin/100000000001:oidc-provider/test-oidc"
	tencentSamlIdpArn = "qcs::cam::uin/100000000001:saml-provider/test-saml"
	tencentRoleArn    = "qcs::cam::uin/100000000001:roleName/mciam-test"
)

func tencentCredSvc(tencent *mockTencentCredService, authMethod constants.AuthMethod, cfgMethod model.AuthMethodType, idp string, cfg map[string]string, kc *mockKeycloakForCred) *CspCredentialService {
	mapping := buildMapping(authMethod, idp, tencentRoleArn, cfgMethod, cfg)
	if authMethod == constants.AuthMethodSAML {
		mapping.CspRoles[0].ExtendedConfig = map[string]interface{}{"saml_client_id": "urn:tencent:cloud:saml"}
	}
	return newCredServiceWithMocks(credServiceDeps{
		aws: &mockAwsCredService{}, gcp: &mockGcpCredService{}, alibaba: &mockAlibabaCredService{}, azure: &mockAzureCredService{},
		tencent: tencent, ibm: &mockIbmCredService{}, kc: kc,
		userRepo: &mockUserRepoForCred{role: stdUserRole()},
		mapRepo:  &mockCspMappingRepo{mapping: mapping},
	})
}

func tencentOidcKC() *mockKeycloakForCred {
	return &mockKeycloakForCred{oidcToken: &gocloak.JWT{AccessToken: "kc_access_token", IDToken: "kc_id_token"}}
}

// 발급: OIDC Config 에 secret_id·secret_key 가 없어도, 있어도 STS 까지 호출한다
func TestGetTemporaryCredentials_Tencent_OIDC_NoLongTermKey(t *testing.T) {
	for name, cfg := range map[string]map[string]string{
		"키 없음":     nil,
		"빈 Config": {},
		"키 있음(무시)": {"secret_id": "id", "secret_key": "key"},
	} {
		t.Run(name, func(t *testing.T) {
			tencent := &mockTencentCredService{oidcResult: tencentSamlCred}
			svc := tencentCredSvc(tencent, constants.AuthMethodOIDC, model.AuthMethodOIDC, tencentOidcIdpArn, cfg, tencentOidcKC())
			cred, err := svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("tencent", "OIDC"))
			require.NoError(t, err)
			assert.Equal(t, "tencent", cred.CspType)
			assert.Equal(t, 1, tencent.calls)
			assert.Equal(t, "test-oidc", tencent.capturedProviderId, "ProviderId 는 IdP ARN 의 마지막 Name")
		})
	}
}

// 발급: SAML Config 에 secret_id·secret_key 가 없어도 STS 까지 호출한다
func TestGetTemporaryCredentials_Tencent_SAML_NoLongTermKey(t *testing.T) {
	for name, cfg := range map[string]map[string]string{
		"키 없음":     nil,
		"키 있음(무시)": {"secret_id": "id", "secret_key": "key"},
	} {
		t.Run(name, func(t *testing.T) {
			tencent := &mockTencentCredService{result: tencentSamlCred}
			svc := tencentCredSvc(tencent, constants.AuthMethodSAML, model.AuthMethodSAML, tencentSamlIdpArn, cfg, samlKC())
			cred, err := svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("tencent", "SAML"))
			require.NoError(t, err)
			assert.Equal(t, "tencent", cred.CspType)
			assert.Equal(t, 1, tencent.calls)
		})
	}
}

// readiness: Tencent OIDC IdP Config 에 필수 키가 없다
func TestIdpConfigRequiredKeys_TencentNoLongTermKey(t *testing.T) {
	assert.Empty(t, idpConfigRequiredKeys("tencent", model.AuthMethodOIDC))
	assert.Empty(t, missingConfigKeys(&model.CspIdpConfig{AuthMethod: model.AuthMethodOIDC, Config: map[string]string{}}, idpConfigRequiredKeys("tencent", model.AuthMethodOIDC)))
}

type capturedTencentRequest struct {
	method string
	header http.Header
	body   map[string]string
}

// fakeTencentSts 실제 STS 대신 요청을 기록하고 주어진 응답을 돌려준다
func fakeTencentSts(t *testing.T, respBody string) (*capturedTencentRequest, func()) {
	t.Helper()
	got := &capturedTencentRequest{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.header = r.Header.Clone()
		b, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(b, &got.body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, respBody)
	}))
	old := tencentStsEndpoint
	tencentStsEndpoint = srv.URL + "/"
	return got, func() { tencentStsEndpoint = old; srv.Close() }
}

const tencentStsOK = `{"Response":{"Credentials":{"TmpSecretId":"tmp-id","TmpSecretKey":"tmp-key","Token":"tmp-token"},"ExpiredTime":4102444800,"RequestId":"r1"}}`

func assertTencentUnsigned(t *testing.T, got *capturedTencentRequest, action string) {
	t.Helper()
	assert.Equal(t, http.MethodPost, got.method)
	assert.Equal(t, "SKIP", got.header.Get("Authorization"), "서명 없이 리터럴 SKIP")
	assert.Equal(t, action, got.header.Get("X-TC-Action"))
	assert.Equal(t, tencentStsVersion, got.header.Get("X-TC-Version"))
	assert.Equal(t, "ap-seoul", got.header.Get("X-TC-Region"))
	for k, v := range got.header {
		assert.NotContains(t, strings.Join(v, " "), "TC3-HMAC-SHA256", k)
	}
}

func TestTencentAssumeRoleWithWebIdentity_UnsignedRequest(t *testing.T) {
	got, done := fakeTencentSts(t, tencentStsOK)
	defer done()
	cred, err := NewTencentCredentialService().AssumeRoleWithWebIdentity(context.Background(), tencentRoleArn, "test-oidc", "id-token", "ap-seoul")
	require.NoError(t, err)
	assertTencentUnsigned(t, got, "AssumeRoleWithWebIdentity")
	assert.Equal(t, tencentRoleArn, got.body["RoleArn"])
	assert.Equal(t, "test-oidc", got.body["ProviderId"])
	assert.Equal(t, "id-token", got.body["WebIdentityToken"])
	assert.True(t, strings.HasPrefix(got.body["RoleSessionName"], "mciam-"))
	assert.Len(t, got.body, 4, "요청 본문은 RoleArn·ProviderId·WebIdentityToken·RoleSessionName 뿐")
	assert.Equal(t, "tmp-id", cred.AccessKeyId)
	assert.Equal(t, "tmp-key", cred.SecretAccessKey)
	assert.Equal(t, "tmp-token", cred.SessionToken)
	assert.Equal(t, "ap-seoul", cred.Region)
}

func TestTencentAssumeRoleWithSAML_UnsignedRequest(t *testing.T) {
	got, done := fakeTencentSts(t, tencentStsOK)
	defer done()
	cred, err := NewTencentCredentialService().AssumeRoleWithSAML(context.Background(), tencentRoleArn, tencentSamlIdpArn, "saml-b64", "ap-seoul")
	require.NoError(t, err)
	assertTencentUnsigned(t, got, "AssumeRoleWithSAML")
	assert.Equal(t, tencentRoleArn, got.body["RoleArn"])
	assert.Equal(t, tencentSamlIdpArn, got.body["PrincipalArn"])
	assert.Equal(t, "saml-b64", got.body["SAMLAssertion"])
	assert.Len(t, got.body, 4, "요청 본문은 RoleArn·PrincipalArn·SAMLAssertion·RoleSessionName 뿐")
	assert.Equal(t, "tmp-id", cred.AccessKeyId)
}

// STS 가 자격증명 없이 응답하면 오류
func TestTencentAssumeRole_EmptyCredentials(t *testing.T) {
	_, done := fakeTencentSts(t, `{"Response":{"Error":{"Code":"InvalidParameter","Message":"x"},"RequestId":"r2"}}`)
	defer done()
	_, err := NewTencentCredentialService().AssumeRoleWithWebIdentity(context.Background(), tencentRoleArn, "test-oidc", "id-token", "ap-seoul")
	require.Error(t, err)
}
