package service

import (
	"testing"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// IAM-TECH-058 3단계: 사용자 발급의 SAML 클라이언트(CspRole → 소속 Config)와 발급 방식

func samlIssueRole(ext string, cfgValues map[string]string) *model.CspRole {
	cfgID := uint(5)
	role := &model.CspRole{ID: 9, CspType: "aws", IamIdentifier: "arn:aws:iam::111111111111:role/mciam-u", IdpIdentifier: testSamlProvider, CspIdpConfigID: &cfgID}
	if ext != "" {
		role.ExtendedConfig = map[string]interface{}{configKeyUserSamlClient: ext}
	}
	if cfgValues != nil {
		role.CspIdpConfig = &model.CspIdpConfig{ID: cfgID, Name: "saml", AuthMethod: model.AuthMethodSAML, IsActive: true, Config: cfgValues,
			CspAccount: &model.CspAccount{CspType: "aws"}}
	}
	return role
}

func TestUserSamlClientIDAndIssueMode(t *testing.T) {
	for _, tc := range []struct {
		name        string
		ext         string
		cfg         map[string]string
		want        string // 비어 있으면 오류
		serviceAcct bool
		errHas      []string
	}{
		{name: "CspRole 값만 (기존 방식, 쌍 없음)", ext: "urn:amazon:webservices", cfg: map[string]string{}, want: "urn:amazon:webservices"},
		{name: "Config 값만 (새 방식)", cfg: map[string]string{configKeyUserSamlClient: "user-saml"}, want: "user-saml", serviceAcct: true},
		{name: "둘 다 있고 다름: CspRole 값을 쓰고 새 방식", ext: "role-saml", cfg: map[string]string{configKeyUserSamlClient: "user-saml"}, want: "role-saml", serviceAcct: true},
		{name: "CspRole 값이 공백이면 Config 값", ext: "  ", cfg: map[string]string{configKeyUserSamlClient: "user-saml"}, want: "user-saml", serviceAcct: true},
		{name: "Config 값이 공백이면 기존 방식", ext: "urn:amazon:webservices", cfg: map[string]string{configKeyUserSamlClient: " "}, want: "urn:amazon:webservices"},
		{name: "둘 다 없음", cfg: map[string]string{}, errHas: []string{"saml_client_id 미등록", "PUT /api/roles/csp/id/9", "IdP Config(id=5)", "config.saml_client_id"}},
		{name: "Config 없음", errHas: []string{"saml_client_id 미등록"}},
		{name: "관리용 기본 클라이언트는 쓰지 않음", ext: defaultManagementSamlClient, cfg: map[string]string{}, errHas: []string{"관리용 SAML 클라이언트"}},
		{name: "Config 의 관리용 클라이언트는 쓰지 않음", ext: "mgmt-saml", cfg: map[string]string{configKeyManagementSamlClient: "mgmt-saml", configKeyUserSamlClient: "user-saml"}, errHas: []string{"관리용 SAML 클라이언트"}, serviceAcct: true},
		{name: "관리용 값을 사용자용으로 대신하지 않음", cfg: map[string]string{configKeyManagementSamlClient: "mgmt-saml"}, errHas: []string{"saml_client_id 미등록"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			role := samlIssueRole(tc.ext, tc.cfg)
			got, err := userSamlClientID(role)
			if tc.want != "" {
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			} else {
				require.Error(t, err)
				assert.ErrorIs(t, err, ErrSAMLConfigMissing, "400 설정 오류")
				for _, s := range tc.errHas {
					assert.Contains(t, err.Error(), s)
				}
			}
			assert.Equal(t, tc.serviceAcct, samlIssueByServiceAccount(role))
		})
	}
	t.Run("aws 가 아니거나 OIDC Config 면 기존 방식", func(t *testing.T) {
		role := samlIssueRole("", map[string]string{configKeyUserSamlClient: "user-saml"})
		role.CspType = "gcp"
		assert.False(t, samlIssueByServiceAccount(role))
		role = samlIssueRole("", map[string]string{configKeyUserSamlClient: "user-saml"})
		role.CspIdpConfig.AuthMethod = model.AuthMethodOIDC
		assert.False(t, samlIssueByServiceAccount(role))
	})
	assert.Equal(t, "arn:aws:iam::111111111111:role/mciam-u,"+testSamlProvider, issueSamlPair(samlIssueRole("", nil)))
}

// CspRole 에 사용자용 saml_client_id 로 관리용 SAML 클라이언트를 저장하지 못한다 (AWS·DB 쓰기 전)
func TestGuardUserSamlClientOnSave(t *testing.T) {
	bad := []string{defaultManagementSamlClient, "mgmt-saml", " mgmt-saml "}
	ext := func(v string) map[string]interface{} { return map[string]interface{}{configKeyUserSamlClient: v} }
	for _, v := range bad {
		f := newMismatchFixture(t)
		before := countCspRoles(t, f.svc)
		calls := []func() error{
			func() error {
				_, err := f.svc.CreateCspRole(&model.CreateCspRoleRequest{CspRoleName: "mciam-new", CspType: "aws", AuthMethod: constants.AuthMethodSAML, CspIdpConfigID: f.ids["S"], ExtendedConfig: ext(v)})
				return err
			},
			func() error {
				_, err := f.svc.CreateCspRoles(&model.CreateCspRolesRequest{CspRoles: []model.CreateCspRoleRequest{
					{CspRoleName: "x", CspType: "gcp"},
					{CspRoleName: "mciam-new", CspType: "aws", AuthMethod: constants.AuthMethodSAML, CspIdpConfigID: f.ids["S"], ExtendedConfig: ext(v)}}})
				return err
			},
			func() error {
				_, _, err := f.svc.ResolveTargetCspRole(&model.CreateCspRoleRequest{CspRoleName: "mciam-new", CspType: "aws", AuthMethod: constants.AuthMethodSAML, CspIdpConfigID: f.ids["S"], ExtendedConfig: ext(v)})
				return err
			},
		}
		role := f.mapped(t, "mciam-a", "S", "created", constants.AuthMethodSAML)
		calls = append(calls, func() error {
			return f.svc.UpdateCspRole(role.ID, &model.CreateCspRoleRequest{ExtendedConfig: ext(v)})
		})
		for i, call := range calls {
			err := call()
			require.Error(t, err, "%q 경로 %d", v, i)
			assert.True(t, IsCspRoleRequestError(err), "400: %v", err)
		}
		assert.Equal(t, before+1, countCspRoles(t, f.svc), "새 레코드를 만들지 않는다")
		assert.Zero(t, f.clients, "AWS 를 부르지 않는다")
		var stored model.CspRole
		require.NoError(t, f.db.First(&stored, role.ID).Error)
		assert.Nil(t, stored.ExtendedConfig[configKeyUserSamlClient], "수정도 저장하지 않는다")
	}
	t.Run("다른 값은 허용", func(t *testing.T) {
		f := newMismatchFixture(t)
		assert.NoError(t, f.svc.guardUserSamlClient(ext("urn:amazon:webservices")))
		assert.NoError(t, f.svc.guardUserSamlClient(nil))
	})
}
