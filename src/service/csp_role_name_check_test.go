package service

// IAM-BUG-062: POST /api/roles/csp 와 batch 도 cspRoles 경로와 같은 이름 규칙을 쓰고, 어긋나면 아무것도 호출하거나 쓰지 않는다

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingKeycloak struct {
	*mockKeycloakService
	samlChecks int
}

func (k *countingKeycloak) CheckSAMLClientConfig(context.Context, string) (string, error) {
	k.samlChecks++
	return "", nil
}

type nameCheckFixture struct {
	svc       *CspRoleService
	api       *fakeAwsRoleAPI
	kc        *countingKeycloak
	awsClient int // 관리용 AWS 클라이언트를 만든 횟수
}

func newNameCheckFixture(t *testing.T) *nameCheckFixture {
	t.Helper()
	f := &nameCheckFixture{kc: &countingKeycloak{mockKeycloakService: &mockKeycloakService{}}}
	f.svc, f.api, _ = newTargetTestService(t, nil)
	f.svc.keycloakService = f.kc
	f.svc.awsRoleClient = func(*model.CspIdpConfig) (awsRoleAPI, error) {
		f.awsClient++
		return f.api, nil
	}
	return f
}

func (f *nameCheckFixture) requireUntouched(t *testing.T) {
	t.Helper()
	assert.Zero(t, f.awsClient, "AWS 클라이언트를 만들지 않는다")
	assert.Zero(t, f.api.getCalls)
	assert.Empty(t, f.api.createCalls)
	assert.Zero(t, f.kc.samlChecks, "Keycloak 을 호출하지 않는다")
	assert.Zero(t, countCspRoles(t, f.svc), "DB 에 쓰지 않는다")
}

func TestCreateCspRole_InvalidNameTouchesNothing(t *testing.T) {
	over := strings.Repeat("a", 59) // mciam- 을 붙이면 65자
	cases := []struct{ name, cspType, role string }{
		{"빈 값", "aws", ""},
		{"공백", "aws", "  "},
		{"탭·줄바꿈", "aws", "\t\n"},
		{"접두사만", "aws", "mciam-"},
		{"앞뒤 공백이 있는 접두사만", "aws", " \tmciam- \n"},
		{"다른 CSP: 접두사만", "gcp", "mciam-"},
		{"cspType 없음: 접두사만", "", " mciam- "},
		{"접두사를 붙여 65자", "aws", over},
		{"접두사가 있는 65자", "aws", "mciam-" + over},
		{"중간 공백", "aws", "a b"},
		{"슬래시", "aws", "a/b"},
		{"콜론", "aws", "a:b"},
		{"한글", "aws", "역할"},
		{"다른 CSP: 빈 값", "gcp", ""},
		{"다른 CSP: 공백", "alibaba", "  "},
		{"cspType 없음: 빈 값", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newNameCheckFixture(t)
			_, err := f.svc.CreateCspRole(&model.CreateCspRoleRequest{CspRoleName: tc.role, CspType: tc.cspType})
			require.Error(t, err)
			assert.True(t, IsCspRoleRequestError(err), "400 으로 응답할 요청 오류: %v", err)
			f.requireUntouched(t)
		})
	}
}

func TestCreateCspRole_ValidAwsNames(t *testing.T) {
	max := strings.Repeat("a", 58) // mciam- 을 붙이면 64자
	cases := []struct{ name, in, want string }{
		{"접두사 없음", "t062", "mciam-t062"},
		{"접두사 있음", "mciam-t062", "mciam-t062"},
		{"앞뒤 공백 제거", " t062 ", "mciam-t062"},
		{"접두사를 붙여 64자", max, "mciam-" + max},
		{"접두사가 있는 64자", "mciam-" + max, "mciam-" + max},
		{"허용 문자", "A9+=,.@_-", "mciam-A9+=,.@_-"},
		{"접두사 뒤에 한 글자", "mciam-a", "mciam-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newNameCheckFixture(t)
			role, err := f.svc.CreateCspRole(&model.CreateCspRoleRequest{CspRoleName: tc.in, CspType: "aws"})
			require.NoError(t, err)
			assert.Equal(t, tc.want, role.Name)
			require.Len(t, f.api.createCalls, 1)
			assert.Equal(t, tc.want, aws.ToString(f.api.createCalls[0].RoleName))
		})
	}
}

// 이미 AWS 에 있는 Role 을 등록하는 요청도 그대로 된다 (생성하지 않음)
func TestCreateCspRole_RegistersExistingAwsRole(t *testing.T) {
	f := newNameCheckFixture(t)
	f.api.roles["mciam-t062-pre"] = fakeAwsRole("mciam-t062-pre", "")
	role, err := f.svc.CreateCspRole(&model.CreateCspRoleRequest{CspRoleName: "mciam-t062-pre", CspType: "aws"})
	require.NoError(t, err)
	assert.Equal(t, "created", role.Status)
	assert.Empty(t, f.api.createCalls)
}

// AWS 이름 규칙은 aws 에만 적용한다. cspType 이 없어도 AWS 로 처리하지 않는다 (기존 동작)
func TestCreateCspRole_AwsRuleOnlyForAws(t *testing.T) {
	long := "a/b 역할:" + strings.Repeat("x", 80)
	for _, cspType := range []string{"gcp", "alibaba", "tencent", "azure", ""} {
		t.Run("cspType="+cspType, func(t *testing.T) {
			f := newNameCheckFixture(t)
			role, err := f.svc.CreateCspRole(&model.CreateCspRoleRequest{CspRoleName: long, CspType: cspType})
			require.NoError(t, err)
			assert.Equal(t, "mciam-"+long, role.Name)
			assert.Zero(t, f.awsClient)
		})
	}
}

// 단건 생성과 cspRoles 경로(ResolveTargetCspRole)의 이름 판정이 같다
func TestCreateCspRole_SameNameRuleAsCspRoles(t *testing.T) {
	names := []string{"", "  ", "mciam-", " mciam- ", "mciam-a", "t062", " t062 ", "mciam-t062", "a b", "a/b", "역할", "a+=,.@_-",
		strings.Repeat("a", 58), strings.Repeat("a", 59)}
	for i, name := range names {
		t.Run(fmt.Sprintf("%d", i), func(t *testing.T) {
			single, target := newNameCheckFixture(t), newNameCheckFixture(t)
			a, errA := single.svc.CreateCspRole(&model.CreateCspRoleRequest{CspRoleName: name, CspType: "aws"})
			b, _, errB := target.svc.ResolveTargetCspRole(&model.CreateCspRoleRequest{CspRoleName: name, CspType: "aws"})
			require.Equal(t, errB == nil, errA == nil, "%q: 단건=%v cspRoles=%v", name, errA, errB)
			if errA != nil {
				assert.Equal(t, errB.Error(), errA.Error())
				assert.True(t, IsCspRoleRequestError(errA))
				return
			}
			assert.Equal(t, b.Name, a.Name)
		})
	}
}

// batch 는 처리 전에 모든 이름을 검사한다. 어느 위치의 이름이 틀려도 앞 항목을 만들지 않는다
func TestCreateCspRoles_InvalidNameTouchesNothing(t *testing.T) {
	saml := model.CreateCspRoleRequest{CspRoleName: "gcp-saml", CspType: "gcp", AuthMethod: constants.AuthMethodSAML,
		ExtendedConfig: map[string]interface{}{"saml_client_id": "client"}}
	ok := model.CreateCspRoleRequest{CspRoleName: "ok", CspType: "aws"}
	bads := map[string]model.CreateCspRoleRequest{
		"빈 값":        {CspRoleName: "", CspType: "aws"},
		"접두사만":       {CspRoleName: "mciam-", CspType: "aws"},
		"공백과 접두사만":   {CspRoleName: " mciam- ", CspType: "gcp"},
		"금지 문자":      {CspRoleName: "a/b", CspType: "aws"},
		"다른 CSP 빈 값": {CspRoleName: " ", CspType: "gcp"},
	}
	for name, bad := range bads {
		for pos := 0; pos < 3; pos++ {
			t.Run(fmt.Sprintf("%s/%d번째", name, pos), func(t *testing.T) {
				f := newNameCheckFixture(t)
				items := []model.CreateCspRoleRequest{saml, ok}
				items = append(items[:pos:pos], append([]model.CreateCspRoleRequest{bad}, items[pos:]...)...)
				roles, err := f.svc.CreateCspRoles(&model.CreateCspRolesRequest{CspRoles: items})
				require.Error(t, err)
				assert.Nil(t, roles)
				assert.True(t, IsCspRoleRequestError(err), "%v", err)
				assert.ErrorContains(t, err, fmt.Sprintf("cspRoles[%d]: ", pos))
				f.requireUntouched(t)
			})
		}
	}
}

func TestCreateCspRoles_ValidNames(t *testing.T) {
	f := newNameCheckFixture(t)
	roles, err := f.svc.CreateCspRoles(&model.CreateCspRolesRequest{CspRoles: []model.CreateCspRoleRequest{
		{CspRoleName: "t062-a", CspType: "aws"},
		{CspRoleName: "mciam-t062-b", CspType: "aws"},
		{CspRoleName: "a/b", CspType: "gcp"},
	}})
	require.NoError(t, err)
	var names []string
	for _, r := range roles {
		names = append(names, r.Name)
	}
	assert.Equal(t, []string{"mciam-t062-a", "mciam-t062-b", "mciam-a/b"}, names)
	assert.Len(t, f.api.createCalls, 2)
}
