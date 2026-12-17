package service

// AWS 이외 CSP 의 CspRole 생성이 요청의 extendedConfig 를 저장한다 (생성 뒤 PUT 불필요)

import (
	"context"
	"testing"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateCspRole_NonAwsSavesExtendedConfig(t *testing.T) {
	cases := []struct {
		csp    string
		method model.AuthMethodType
		ext    map[string]interface{}
	}{
		{"gcp", model.AuthMethodSAML, map[string]interface{}{"saml_client_id": "//iam.googleapis.com/projects/1/locations/global/workloadIdentityPools/p/providers/saml"}},
		{"alibaba", model.AuthMethodSAML, map[string]interface{}{"saml_client_id": "urn:alibaba:cloudcomputing"}},
		{"tencent", model.AuthMethodSAML, map[string]interface{}{"saml_client_id": "urn:tencent:cloud:saml"}},
		{"azure", model.AuthMethodOIDC, map[string]interface{}{"note": "kept", "n": float64(1)}},
	}
	for _, tc := range cases {
		t.Run(tc.csp, func(t *testing.T) {
			svc := newTestCspRoleService(t)
			cfg := seedIdpConfig(t, svc.db, tc.csp+"-cfg", tc.csp, tc.method, true, map[string]string{})
			role, err := svc.CreateCspRole(&model.CreateCspRoleRequest{
				CspRoleName: "mciam-" + tc.csp + "-ext", CspType: tc.csp, AuthMethod: constants.AuthMethod(tc.method),
				IdpIdentifier: "idp", IamIdentifier: "iam", CspIdpConfigID: uintPtr(cfg.ID), ExtendedConfig: tc.ext,
			})
			require.NoError(t, err)
			assert.Equal(t, tc.ext, role.ExtendedConfig, "응답")
			saved, err := svc.cspRoleRepo.GetRoleByID(role.ID)
			require.NoError(t, err)
			assert.Equal(t, tc.ext, saved.ExtendedConfig, "DB 에 저장된 값")
		})
	}

	t.Run("extendedConfig 없음은 그대로 비어 있음", func(t *testing.T) {
		svc := newTestCspRoleService(t)
		cfg := seedIdpConfig(t, svc.db, "ali-oidc", "alibaba", model.AuthMethodOIDC, true, map[string]string{"audience": "a"})
		role, err := svc.CreateCspRole(&model.CreateCspRoleRequest{CspRoleName: "mciam-ali-plain", CspType: "alibaba", AuthMethod: constants.AuthMethodOIDC,
			IdpIdentifier: "idp", IamIdentifier: "iam", CspIdpConfigID: uintPtr(cfg.ID)})
		require.NoError(t, err)
		saved, err := svc.cspRoleRepo.GetRoleByID(role.ID)
		require.NoError(t, err)
		assert.Empty(t, saved.ExtendedConfig)
	})
}

func TestCreateCspRoles_BatchNonAwsSavesExtendedConfig(t *testing.T) {
	svc := newTestCspRoleService(t)
	gcp := seedIdpConfig(t, svc.db, "gcp-saml", "gcp", model.AuthMethodSAML, true, map[string]string{})
	tc := seedIdpConfig(t, svc.db, "tc-saml", "tencent", model.AuthMethodSAML, true, map[string]string{})
	roles, err := svc.CreateCspRoles(&model.CreateCspRolesRequest{CspRoles: []model.CreateCspRoleRequest{
		{CspRoleName: "mciam-gcp-b", CspType: "gcp", AuthMethod: constants.AuthMethodSAML, IdpIdentifier: "idp", IamIdentifier: "iam",
			CspIdpConfigID: uintPtr(gcp.ID), ExtendedConfig: map[string]interface{}{"saml_client_id": "gcp-client"}},
		{CspRoleName: "mciam-tc-b", CspType: "tencent", AuthMethod: constants.AuthMethodSAML, IdpIdentifier: "idp", IamIdentifier: "iam",
			CspIdpConfigID: uintPtr(tc.ID), ExtendedConfig: map[string]interface{}{"saml_client_id": "urn:tencent:cloud:saml"}},
	}})
	require.NoError(t, err)
	require.Len(t, roles, 2)
	for i, want := range []string{"gcp-client", "urn:tencent:cloud:saml"} {
		saved, err := svc.cspRoleRepo.GetRoleByID(roles[i].ID)
		require.NoError(t, err)
		assert.Equal(t, want, saved.ExtendedConfig["saml_client_id"])
	}
}

// 관리용 SAML 클라이언트 값은 AWS 와 같은 검사로 거절하고 저장하지 않는다
func TestCreateCspRole_NonAwsGuardsManagementSamlClient(t *testing.T) {
	svc := newTestCspRoleService(t)
	cfg := seedIdpConfig(t, svc.db, "ali-saml", "alibaba", model.AuthMethodSAML, true, map[string]string{})
	_, err := svc.CreateCspRole(&model.CreateCspRoleRequest{CspRoleName: "mciam-ali-bad", CspType: "alibaba", AuthMethod: constants.AuthMethodSAML,
		IdpIdentifier: "idp", IamIdentifier: "iam", CspIdpConfigID: uintPtr(cfg.ID),
		ExtendedConfig: map[string]interface{}{"saml_client_id": defaultManagementSamlClient}})
	require.Error(t, err)
	assert.True(t, IsCspRoleRequestError(err), "%v", err)
	existing, err := svc.cspRoleRepo.GetCspRoleByName("mciam-ali-bad", "alibaba")
	require.NoError(t, err)
	assert.Nil(t, existing, "저장되지 않는다")
}

// 이미 있는 비AWS CspRole 을 같은 이름으로 다시 보내면 기존 레코드를 그대로 돌려준다(값을 바꾸려면 PUT)
func TestCreateCspRole_NonAwsExistingUnchanged(t *testing.T) {
	svc := newTestCspRoleService(t)
	cfg := seedIdpConfig(t, svc.db, "tc-saml2", "tencent", model.AuthMethodSAML, true, map[string]string{})
	req := func(client string) *model.CreateCspRoleRequest {
		return &model.CreateCspRoleRequest{CspRoleName: "mciam-tc-again", CspType: "tencent", AuthMethod: constants.AuthMethodSAML,
			IdpIdentifier: "idp", IamIdentifier: "iam", CspIdpConfigID: uintPtr(cfg.ID), ExtendedConfig: map[string]interface{}{"saml_client_id": client}}
	}
	first, err := svc.CreateCspRole(req("first"))
	require.NoError(t, err)
	again, err := svc.CreateCspRole(req("second"))
	require.NoError(t, err)
	assert.Equal(t, first.ID, again.ID)
	saved, err := svc.cspRoleRepo.GetRoleByID(first.ID)
	require.NoError(t, err)
	assert.Equal(t, "first", saved.ExtendedConfig["saml_client_id"])
}

// 생성 뒤 Keycloak 확인: 발급 사전 확인과 같은 기준 (gcp 는 존재만, alibaba·tencent 는 mapper 까지), saml_client_id 없으면 안내
type roleSamlCheckKC struct {
	mockKeycloakService
	exists, config []string
}

func (k *roleSamlCheckKC) CheckSAMLClientExists(_ context.Context, id string) (string, error) {
	k.exists = append(k.exists, id)
	return "", nil
}
func (k *roleSamlCheckKC) CheckSAMLClientConfig(_ context.Context, id string) (string, error) {
	k.config = append(k.config, id)
	return "", nil
}

func TestEnsureKeycloakClientForCspRole_NonAwsSaml(t *testing.T) {
	kc := &roleSamlCheckKC{}
	svc := &CspRoleService{keycloakService: kc}
	role := &model.CspRole{ID: 9}
	samlReq := func(csp, client string) *model.CreateCspRoleRequest {
		r := &model.CreateCspRoleRequest{CspType: csp, AuthMethod: constants.AuthMethodSAML}
		if client != "" {
			r.ExtendedConfig = map[string]interface{}{"saml_client_id": client}
		}
		return r
	}
	require.NoError(t, svc.ensureKeycloakClientForCspRole(samlReq("gcp", "g"), role))
	require.NoError(t, svc.ensureKeycloakClientForCspRole(samlReq("alibaba", "a"), role))
	require.NoError(t, svc.ensureKeycloakClientForCspRole(samlReq("tencent", "t"), role))
	assert.Equal(t, []string{"g"}, kc.exists, "gcp 는 존재만")
	assert.Equal(t, []string{"a", "t"}, kc.config, "alibaba·tencent 는 mapper 까지")

	for _, csp := range []string{"gcp", "alibaba", "tencent"} {
		err := svc.ensureKeycloakClientForCspRole(samlReq(csp, ""), role)
		require.Error(t, err, csp)
		assert.Contains(t, err.Error(), "saml_client_id is not set", csp)
	}
}
