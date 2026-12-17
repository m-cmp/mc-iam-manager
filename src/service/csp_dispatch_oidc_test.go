package service

// 발급 디스패처(GetTemporaryCredentials) → CSP 서비스 호출 인자: gcp·azure·alibaba OIDC

import (
	"context"
	"testing"

	"github.com/Nerzal/gocloak/v13"
	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oidcKCWithIDToken access·ID 토큰이 서로 다른 Keycloak mock. 어느 토큰을 넘겼는지 구분한다
func oidcKCWithIDToken() *mockKeycloakForCred {
	return &mockKeycloakForCred{oidcToken: &gocloak.JWT{AccessToken: "kc_access_token", IDToken: "kc_id_token"}}
}

func dispatchOIDC(t *testing.T, deps credServiceDeps, mapping *model.RoleMasterCspRoleMapping, cspType, region string) (*model.CspCredentialResponse, error) {
	t.Helper()
	deps.userRepo = &mockUserRepoForCred{role: stdUserRole()}
	deps.mapRepo = &mockCspMappingRepo{mapping: mapping}
	if deps.aws == nil {
		deps.aws = &mockAwsCredService{}
	}
	if deps.gcp == nil {
		deps.gcp = &mockGcpCredService{}
	}
	if deps.alibaba == nil {
		deps.alibaba = &mockAlibabaCredService{}
	}
	if deps.azure == nil {
		deps.azure = &mockAzureCredService{}
	}
	if deps.tencent == nil {
		deps.tencent = &mockTencentCredService{}
	}
	svc := newCredServiceWithMocks(deps)
	return svc.GetTemporaryCredentials(context.Background(), 1, "kc", &model.CspCredentialRequest{
		WorkspaceID: "1", CspType: cspType, Region: region, AuthMethod: "OIDC"})
}

func TestDispatch_GcpOIDC(t *testing.T) {
	const wif = "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/kc"
	const sa = "reader@p.iam.gserviceaccount.com"
	gcp := &mockGcpCredService{result: &model.CspCredentialResponse{CspType: "gcp", AccessToken: "ya29.x", TokenType: "Bearer"}}
	cred, err := dispatchOIDC(t, credServiceDeps{gcp: gcp, kc: oidcKCWithIDToken()},
		buildMapping(constants.AuthMethodOIDC, wif, sa, model.AuthMethodOIDC, nil), "gcp", "")
	require.NoError(t, err)
	require.Equal(t, 1, gcp.calls)
	assert.Equal(t, wif, gcp.lastWif, "WIF provider = CspRole idp_identifier")
	assert.Equal(t, sa, gcp.lastSA, "서비스 계정 = CspRole iam_identifier")
	assert.Equal(t, "kc_id_token", gcp.lastToken, "GCP WIF 는 ID 토큰(aud 단일 값)을 쓴다")
	assert.Equal(t, "jwt", gcp.lastTokenType)
	assert.Equal(t, "ya29.x", cred.AccessToken)
	assert.Equal(t, "OIDC", cred.AuthMethod)
	assert.Equal(t, RegionSourceNone, cred.RegionSource, "gcp 는 리전 없이 진행")

	// Keycloak 실패면 GCP 를 부르지 않는다
	gcp2 := &mockGcpCredService{}
	_, err = dispatchOIDC(t, credServiceDeps{gcp: gcp2, kc: &mockKeycloakForCred{oidcErr: errKeycloakFail}},
		buildMapping(constants.AuthMethodOIDC, wif, sa, model.AuthMethodOIDC, nil), "gcp", "")
	require.Error(t, err)
	assert.Zero(t, gcp2.calls)
}

func TestDispatch_AzureOIDC(t *testing.T) {
	cfg := map[string]string{"tenant_id": "tenant-1", "client_id": "client-1"}
	azure := &mockAzureCredService{result: azureOidcCred}
	cred, err := dispatchOIDC(t, credServiceDeps{azure: azure, kc: oidcKCWithIDToken()},
		buildMapping(constants.AuthMethodOIDC, "fic-name", "client-1", model.AuthMethodOIDC, cfg), "azure", "")
	require.NoError(t, err)
	require.Equal(t, 1, azure.calls)
	assert.Equal(t, "tenant-1", azure.lastTenant, "tenant_id 는 IdP Config 에서")
	assert.Equal(t, "client-1", azure.lastClient, "client_id 는 IdP Config 에서")
	assert.Equal(t, "kc_access_token", azure.lastJWT, "Azure FIC 는 access 토큰(aud 에 FIC audiences 값 포함)을 쓴다")
	assert.Equal(t, "azure_access_token", cred.AccessToken)

	for name, bad := range map[string]map[string]string{
		"tenant_id 없음": {"client_id": "client-1"},
		"client_id 없음": {"tenant_id": "tenant-1"},
	} {
		az := &mockAzureCredService{result: azureOidcCred}
		_, err := dispatchOIDC(t, credServiceDeps{azure: az, kc: oidcKCWithIDToken()},
			buildMapping(constants.AuthMethodOIDC, "fic-name", "client-1", model.AuthMethodOIDC, bad), "azure", "")
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "tenant_id and client_id", name)
		assert.Zero(t, az.calls, "%s: Azure 를 부르지 않는다", name)
	}
}

func TestDispatch_AlibabaOIDC(t *testing.T) {
	const provider = "acs:ram::1:oidc-provider/kc"
	const role = "acs:ram::1:role/mciam-ro"
	ali := &mockAlibabaCredService{oidcResult: alibabaOidcCred}
	cred, err := dispatchOIDC(t, credServiceDeps{alibaba: ali, kc: oidcKCWithIDToken()},
		buildMapping(constants.AuthMethodOIDC, provider, role, model.AuthMethodOIDC, map[string]string{"audience": "mciam-oidc-Client"}), "alibaba", "ap-southeast-1")
	require.NoError(t, err)
	require.Equal(t, 1, ali.oidcCalls)
	assert.Equal(t, provider, ali.lastOidcProvider)
	assert.Equal(t, role, ali.lastOidcRole)
	assert.Equal(t, "kc_id_token", ali.lastOidcToken, "Alibaba STS 는 ID 토큰을 쓴다")
	assert.Equal(t, "mciam-oidc-Client", ali.lastOidcAudience, "audience 는 IdP Config 에서")
	assert.Equal(t, "ap-southeast-1", ali.lastOidcRegion, "요청 리전")
	assert.Equal(t, "STS_ALIBABA_OIDC", cred.AccessKeyId)

	// ID 토큰이 없으면 access 토큰으로 대신한다(기존 동작), audience 가 없으면 빈 값
	ali2 := &mockAlibabaCredService{oidcResult: alibabaOidcCred}
	_, err = dispatchOIDC(t, credServiceDeps{alibaba: ali2, kc: oidcKC()},
		buildMapping(constants.AuthMethodOIDC, provider, role, model.AuthMethodOIDC, nil), "alibaba", "")
	require.NoError(t, err)
	assert.Equal(t, "kc_access_token", ali2.lastOidcToken)
	assert.Equal(t, "", ali2.lastOidcAudience)
	assert.Equal(t, "ap-northeast-2", ali2.lastOidcRegion, "요청·계정 리전이 없으면 서울")
}
