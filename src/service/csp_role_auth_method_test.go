package service

import (
	"testing"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// IAM-TECH-058 2단계: 매핑된 Role 의 Config 를 다른 인증 방식으로 바꾸는 요청 거절

type mismatchFixture struct {
	*mgmtFixture
	svc     *CspRoleService
	api     *fakeAwsRoleAPI
	clients int
}

func newMismatchFixture(t *testing.T) *mismatchFixture {
	f := &mismatchFixture{mgmtFixture: newMgmtFixture(t, mgmtCfg{name: "O"}, mgmtCfg{name: "P"}, mgmtCfg{name: "S", saml: true})}
	f.svc, f.api = NewCspRoleService(f.db, &mockKeycloakService{}), newFakeAwsRoleAPI()
	f.svc.awsRoleClient = func(*model.CspIdpConfig) (awsRoleAPI, error) {
		f.clients++
		return f.api, nil
	}
	return f
}

func (f *mismatchFixture) mapped(t *testing.T, name, cfg, status string, methods ...constants.AuthMethod) *model.CspRole {
	t.Helper()
	role := f.role(t, name, cfg)
	require.NoError(t, f.db.Model(role).Update("status", status).Error)
	for i, m := range methods {
		require.NoError(t, f.db.Create(&model.RoleMasterCspRoleMapping{RoleID: uint(100 + i), CspRoleID: role.ID, AuthMethod: m}).Error)
	}
	f.api.roles[name] = fakeAwsRole(name, oidcOkDoc)
	return role
}

func (f *mismatchFixture) configOf(t *testing.T, id uint) string {
	t.Helper()
	role, err := f.svc.cspRoleRepo.GetRoleByID(id)
	require.NoError(t, err)
	for name, cfg := range f.ids {
		if cfg != nil && role.CspIdpConfigID != nil && *cfg == *role.CspIdpConfigID {
			return name
		}
	}
	return ""
}

func TestMappedRoleConfigCannotChangeAuthMethod(t *testing.T) {
	oidc, saml := constants.AuthMethodOIDC, constants.AuthMethodSAML
	cases := []struct {
		name     string
		from, to string
		methods  []constants.AuthMethod
		ok       bool
	}{
		{"OIDC 매핑 → SAML Config", "O", "S", []constants.AuthMethod{oidc}, false},
		{"SAML 매핑 → OIDC Config", "S", "O", []constants.AuthMethod{saml}, false},
		{"빈 방식은 OIDC", "O", "S", []constants.AuthMethod{""}, false},
		{"두 방식 매핑 → SAML Config", "O", "S", []constants.AuthMethod{oidc, saml}, false},
		{"Config 없음 → 다른 방식", "", "S", []constants.AuthMethod{oidc}, false},
		{"같은 방식의 다른 Config", "O", "P", []constants.AuthMethod{oidc}, true},
		{"매핑 없음", "O", "S", nil, true},
		{"이미 어긋났지만 Config 는 그대로", "S", "S", []constants.AuthMethod{oidc}, true},
	}
	paths := map[string]func(*mismatchFixture, *model.CspRole, model.CreateCspRoleRequest) error{
		"수정": func(f *mismatchFixture, r *model.CspRole, req model.CreateCspRoleRequest) error {
			return f.svc.UpdateCspRole(r.ID, &model.CreateCspRoleRequest{CspIdpConfigID: req.CspIdpConfigID, Description: "new"})
		},
		"다시 등록": func(f *mismatchFixture, _ *model.CspRole, req model.CreateCspRoleRequest) error {
			_, err := f.svc.CreateCspRole(&req)
			return err
		},
		"failed 레코드 다시 등록": func(f *mismatchFixture, _ *model.CspRole, req model.CreateCspRoleRequest) error {
			_, err := f.svc.CreateCspRole(&req)
			return err
		},
		"cspRoles 로 failed 레코드 다시 저장": func(f *mismatchFixture, _ *model.CspRole, req model.CreateCspRoleRequest) error {
			_, _, err := f.svc.ResolveTargetCspRole(&req)
			return err
		},
	}
	for path, call := range paths {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				f := newMismatchFixture(t)
				status := "created"
				if path != "수정" && path != "다시 등록" {
					status = "failed"
				}
				role := f.mapped(t, "mciam-a", tc.from, status, tc.methods...)
				method := oidc
				if tc.to == "S" {
					method = saml
				}
				err := call(f, role, model.CreateCspRoleRequest{CspRoleName: "mciam-a", CspType: "aws", AuthMethod: method, CspIdpConfigID: f.ids[tc.to], Description: "new"})
				if !tc.ok {
					assert.True(t, IsCspRoleRequestError(err), "%v", err)
					assert.ErrorContains(t, err, "is mapped with authMethod")
					assert.Equal(t, tc.from, f.configOf(t, role.ID), "DB 를 바꾸지 않는다")
					assert.Zero(t, f.clients, "AWS 를 부르지 않는다")
					return
				}
				require.NoError(t, err)
				assert.Equal(t, tc.to, f.configOf(t, role.ID))
			})
		}
	}
}

func TestMappedRoleAuthMethodLookupFailureChangesNothing(t *testing.T) {
	f := newMismatchFixture(t)
	role := f.mapped(t, "mciam-a", "O", "created", constants.AuthMethodOIDC)
	failQueries(t, f.db, "mcmp_role_csp_role_mappings")
	err := f.svc.UpdateCspRole(role.ID, &model.CreateCspRoleRequest{CspIdpConfigID: f.ids["S"]})
	require.Error(t, err)
	assert.False(t, IsCspRoleRequestError(err), "조회 실패는 요청 오류가 아니다")
	assert.Equal(t, "O", f.configOf(t, role.ID))
}

// batch 는 어느 위치에 있어도 첫 항목을 처리하기 전에 거절한다
func TestCreateCspRoles_AuthMethodMismatchTouchesNothing(t *testing.T) {
	for pos := 0; pos < 3; pos++ {
		f := newMismatchFixture(t)
		role := f.mapped(t, "mciam-bad", "O", "created", constants.AuthMethodOIDC)
		before := countCspRoles(t, f.svc)
		ok := func(name string) model.CreateCspRoleRequest {
			return model.CreateCspRoleRequest{CspRoleName: name, CspType: "gcp"}
		}
		items := []model.CreateCspRoleRequest{ok("x"), ok("y")}
		bad := model.CreateCspRoleRequest{CspRoleName: "bad", CspType: "aws", AuthMethod: constants.AuthMethodSAML, CspIdpConfigID: f.ids["S"]}
		items = append(items[:pos:pos], append([]model.CreateCspRoleRequest{bad}, items[pos:]...)...)
		_, err := f.svc.CreateCspRoles(&model.CreateCspRolesRequest{CspRoles: items})
		assert.True(t, IsCspRoleRequestError(err), "%v", err)
		assert.ErrorContains(t, err, "cspRoles["+string(rune('0'+pos))+"]: ")
		assert.Equal(t, before, countCspRoles(t, f.svc))
		assert.Zero(t, f.clients)
		assert.Equal(t, "O", f.configOf(t, role.ID))
	}
}

// 이미 어긋난 Role 도 정책 해제와 삭제의 Config 를 정할 수 있고, 매핑을 해제하면 Config 를 바꿀 수 있다
func TestMismatchedRoleCanBeCleanedUp(t *testing.T) {
	f := newMismatchFixture(t)
	role := f.mapped(t, "mciam-a", "S", "created", constants.AuthMethodOIDC)
	cfg, err := NewCspPolicyService(f.db, nil).resolveBindingIdpConfig(role, false)
	require.NoError(t, err)
	assert.Equal(t, "S", cfg.Name)
	require.Error(t, f.svc.UpdateCspRole(role.ID, &model.CreateCspRoleRequest{CspIdpConfigID: nil, CspRoleName: "other"}), "AWS Role 이름 변경은 지금처럼 거절한다")
	require.NoError(t, f.svc.UpdateCspRole(role.ID, &model.CreateCspRoleRequest{CspIdpConfigID: f.ids["O"]}), "매핑과 같은 방식으로는 고칠 수 있다")
	require.NoError(t, f.db.Where("csp_role_id = ?", role.ID).Delete(&model.RoleMasterCspRoleMapping{}).Error)
	require.NoError(t, f.svc.UpdateCspRole(role.ID, &model.CreateCspRoleRequest{CspIdpConfigID: f.ids["S"]}))
	assert.Equal(t, "S", f.configOf(t, role.ID))
}
