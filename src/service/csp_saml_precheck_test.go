package service

// SAML 발급 사전 체크 공통화: gcp·alibaba·tencent 는 saml_client_id 필수(IdP identifier 로 대신하지 않음),
// Keycloak SAML 클라이언트 확인(gcp 는 존재만, 그 밖은 Role attribute mapper 까지)

import (
	"context"
	"errors"
	"testing"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// precheckKC 어떤 확인 함수를 어떤 clientID 로 불렀는지 기록하고 정한 오류를 돌려준다
type precheckKC struct {
	mockKeycloakForCred
	configChecks, existsChecks, assertions []string
	checkErr                               error
}

func (m *precheckKC) CheckSAMLClientConfig(_ context.Context, clientID string) (string, error) {
	m.configChecks = append(m.configChecks, clientID)
	return "", m.checkErr
}

func (m *precheckKC) CheckSAMLClientExists(_ context.Context, clientID string) (string, error) {
	m.existsChecks = append(m.existsChecks, clientID)
	return "", m.checkErr
}

func (m *precheckKC) GetSamlAssertionByServiceAccount(_ context.Context, audience string) (string, error) {
	m.assertions = append(m.assertions, audience)
	return "assertion", nil
}

// precheckGcp·precheckAlibaba STS(토큰 교환) 호출 횟수를 센다
type precheckGcp struct {
	mockGcpCredService
	calls int
}

func (m *precheckGcp) ExchangeTokenAndImpersonate(ctx context.Context, wif, sa, token, tokenType string) (*model.CspCredentialResponse, error) {
	m.calls++
	return m.mockGcpCredService.ExchangeTokenAndImpersonate(ctx, wif, sa, token, tokenType)
}

type precheckAlibaba struct {
	mockAlibabaCredService
	calls int
}

func (m *precheckAlibaba) AssumeRoleWithSAML(ctx context.Context, provider, role, assertion, region string) (*model.CspCredentialResponse, error) {
	m.calls++
	return m.mockAlibabaCredService.AssumeRoleWithSAML(ctx, provider, role, assertion, region)
}

type precheckFixture struct {
	kc      *precheckKC
	gcp     *precheckGcp
	alibaba *precheckAlibaba
	tencent *mockTencentCredService
	svc     *CspCredentialService
}

func newPrecheckFixture(samlClientID string, checkErr error) *precheckFixture {
	f := &precheckFixture{
		kc:      &precheckKC{checkErr: checkErr},
		gcp:     &precheckGcp{mockGcpCredService: mockGcpCredService{result: &model.CspCredentialResponse{CspType: "gcp", AccessToken: "ya29"}}},
		alibaba: &precheckAlibaba{mockAlibabaCredService: mockAlibabaCredService{result: &model.CspCredentialResponse{CspType: "alibaba", AccessKeyId: "STS"}}},
		tencent: &mockTencentCredService{result: tencentSamlCred},
	}
	mapping := buildMapping(constants.AuthMethodSAML, idpArn, roleArn, model.AuthMethodSAML, map[string]string{"secret_id": "id", "secret_key": "key"})
	if samlClientID != "" {
		mapping.CspRoles[0].ExtendedConfig = map[string]interface{}{"saml_client_id": samlClientID}
	}
	f.svc = newCredServiceWithMocks(credServiceDeps{
		aws: &mockAwsCredService{}, gcp: &mockGcpCredService{}, alibaba: &mockAlibabaCredService{}, azure: &mockAzureCredService{},
		tencent: f.tencent, ibm: &mockIbmCredService{}, kc: f.kc,
		userRepo: &mockUserRepoForCred{role: stdUserRole()},
		mapRepo:  &mockCspMappingRepo{mapping: mapping},
	})
	// 호출 횟수를 세는 STS mock 으로 바꾼다
	f.svc.gcpCredService = f.gcp
	f.svc.alibabaCredService = f.alibaba
	return f
}

func (f *precheckFixture) issue(csp string) (*model.CspCredentialResponse, error) {
	return f.svc.GetTemporaryCredentials(context.Background(), 1, "kc", req(csp, "SAML"))
}

func (f *precheckFixture) stsCalls(csp string) int {
	switch csp {
	case "gcp":
		return f.gcp.calls
	case "alibaba":
		return f.alibaba.calls
	}
	return f.tencent.calls
}

// saml_client_id 가 없으면 IdP identifier 로 대신하지 않고 설정 누락(400)으로 멈춘다. Keycloak·STS 를 부르지 않는다
func TestSamlPrecheck_SamlClientIDRequired(t *testing.T) {
	for _, csp := range []string{"gcp", "alibaba", "tencent"} {
		t.Run(csp, func(t *testing.T) {
			for _, v := range []string{"", "   "} {
				f := newPrecheckFixture(v, nil)
				_, err := f.issue(csp)
				require.Error(t, err)
				assert.True(t, errors.Is(err, ErrSAMLConfigMissing), "%v", err)
				assert.Contains(t, err.Error(), "saml_client_id 미등록")
				assert.Contains(t, err.Error(), `PUT /api/roles/csp/id/0 {"extendedConfig":{"saml_client_id":`)
				assert.Empty(t, f.kc.configChecks)
				assert.Empty(t, f.kc.existsChecks)
				assert.Empty(t, f.kc.assertions, "IdP identifier 로 assertion 을 받지 않는다")
				assert.Zero(t, f.stsCalls(csp))
			}
		})
	}
}

// Keycloak 확인: gcp 는 존재만, alibaba·tencent 는 Role mapper 까지. 통과하면 그 clientID 로 assertion 을 받는다
func TestSamlPrecheck_KeycloakCheckPerCsp(t *testing.T) {
	cases := []struct {
		csp            string
		config, exists int
	}{{"gcp", 0, 1}, {"alibaba", 1, 0}, {"tencent", 1, 0}}
	for _, tc := range cases {
		t.Run(tc.csp, func(t *testing.T) {
			f := newPrecheckFixture("saml-client", nil)
			cred, err := f.issue(tc.csp)
			require.NoError(t, err)
			assert.Equal(t, tc.csp, cred.CspType)
			assert.Len(t, f.kc.configChecks, tc.config)
			assert.Len(t, f.kc.existsChecks, tc.exists)
			assert.Equal(t, []string{"saml-client"}, f.kc.assertions)
			assert.Equal(t, 1, f.stsCalls(tc.csp))
		})
	}
}

// Keycloak 에 클라이언트가 없다고 확인되면 설정 누락(400), 확인 자체가 실패하면 설정 누락이 아니다(500). 둘 다 STS 를 부르지 않는다
func TestSamlPrecheck_KeycloakErrors(t *testing.T) {
	for _, csp := range []string{"gcp", "alibaba", "tencent"} {
		t.Run(csp, func(t *testing.T) {
			f := newPrecheckFixture("saml-client", samlConfigMissingErrorf("SAML 클라이언트 'saml-client' 없음"))
			_, err := f.issue(csp)
			assert.True(t, errors.Is(err, ErrSAMLConfigMissing), "%v", err)
			assert.Contains(t, err.Error(), "[설정 누락: Keycloak] SAML 클라이언트 'saml-client' 확인 실패")
			assert.Empty(t, f.kc.assertions)
			assert.Zero(t, f.stsCalls(csp))

			f = newPrecheckFixture("saml-client", errors.New("Keycloak admin 로그인 실패"))
			_, err = f.issue(csp)
			require.Error(t, err)
			assert.False(t, errors.Is(err, ErrSAMLConfigMissing), "%v", err)
			assert.Zero(t, f.stsCalls(csp))
		})
	}
}

// CheckSAMLClientExists: Role mapper 가 없어도 클라이언트가 있으면 통과, 없으면 설정 누락. CheckSAMLClientConfig 는 mapper 를 요구한다
func TestCheckSAMLClientExists(t *testing.T) {
	noMapper := fakeSamlKeycloak{clients: "[" + clientJSON("c1", samlTestClient) + "]", mappers: map[string]string{"c1": otherMapperJSON}}
	useFakeSamlKeycloak(t, &noMapper)
	_, err := NewKeycloakService().CheckSAMLClientExists(context.Background(), samlTestClient)
	require.NoError(t, err)
	assert.Empty(t, noMapper.mapperIDs(), "존재만 확인하면 mapper 를 조회하지 않는다")
	_, err = NewKeycloakService().CheckSAMLClientConfig(context.Background(), samlTestClient)
	assert.True(t, isSAMLConfigMissing(err), "%v", err)

	missing := fakeSamlKeycloak{clients: "[" + clientJSON("c0", "other") + "]"}
	useFakeSamlKeycloak(t, &missing)
	_, err = NewKeycloakService().CheckSAMLClientExists(context.Background(), samlTestClient)
	assert.True(t, isSAMLConfigMissing(err), "%v", err)

	down := fakeSamlKeycloak{loginStatus: 500}
	useFakeSamlKeycloak(t, &down)
	_, err = NewKeycloakService().CheckSAMLClientExists(context.Background(), samlTestClient)
	require.Error(t, err)
	assert.False(t, isSAMLConfigMissing(err), "로그인 실패는 설정 누락이 아니다")
}
