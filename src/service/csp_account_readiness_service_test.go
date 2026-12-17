package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Nerzal/gocloak/v13"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ── readiness 전용 fake ──────────────────────────────────────────────────────

type fakeRdAccountRepo struct{ account *model.CspAccount }

func (f *fakeRdAccountRepo) GetByID(id uint) (*model.CspAccount, error) {
	if f.account == nil || f.account.ID != id {
		return nil, nil
	}
	return f.account, nil
}

type fakeRdIdpRepo struct{ configs []*model.CspIdpConfig }

func (f *fakeRdIdpRepo) List(filter *model.CspIdpConfigFilter) ([]*model.CspIdpConfig, error) {
	return f.configs, nil
}

type fakeRdRoleRepo struct{ roles []*model.CspRole }

func (f *fakeRdRoleRepo) FindForAccountReadiness(cspType string, accountID uint) ([]*model.CspRole, error) {
	return f.roles, nil
}

type fakeRdMappingRepo struct {
	counts  map[uint]int
	methods map[uint][]string
}

func (f *fakeRdMappingRepo) AuthMethodsByCspRoleIDs([]uint) (map[uint][]string, error) {
	return f.methods, nil
}

func (f *fakeRdMappingRepo) CountMappingsByCspRoleIDs(ids []uint) (map[uint]int, error) {
	if f.counts == nil {
		return map[uint]int{}, nil
	}
	return f.counts, nil
}

type fakeRdTokens struct {
	ccErr, impErr error
	impCalls      int
}

func (f *fakeRdTokens) GetClientCredentialsToken(ctx context.Context) (*gocloak.JWT, error) {
	if f.ccErr != nil {
		return nil, f.ccErr
	}
	return &gocloak.JWT{AccessToken: "cc"}, nil
}

func (f *fakeRdTokens) GetImpersonationTokenByServiceAccount(ctx context.Context) (*gocloak.JWT, error) {
	f.impCalls++
	if f.impErr != nil {
		return nil, f.impErr
	}
	return &gocloak.JWT{AccessToken: "imp"}, nil
}

type fakeRdConnTester struct {
	errs  map[uint]error
	calls []uint
	// limits 호출마다 남은 시간 제한 (없으면 0)
	limits []time.Duration
}

func (f *fakeRdConnTester) TestConnection(ctx context.Context, id uint) error {
	f.calls = append(f.calls, id)
	var limit time.Duration
	if d, ok := ctx.Deadline(); ok {
		limit = time.Until(d)
	}
	f.limits = append(f.limits, limit)
	return f.errs[id]
}

type fakeRdAssumer struct {
	errs    map[string]error // roleArn -> err
	calls   []string
	regions []string
}

func (f *fakeRdAssumer) AssumeRoleWithWebIdentity(ctx context.Context, roleArn, kcUserId, token, idpArn, region string) (*model.CspCredentialResponse, error) {
	f.calls = append(f.calls, roleArn)
	f.regions = append(f.regions, region)
	if err := f.errs[roleArn]; err != nil {
		return nil, err
	}
	return &model.CspCredentialResponse{AccessKeyId: "AKIA-SECRET"}, nil
}

// ── fixture ──────────────────────────────────────────────────────────────────

const (
	rdIdp  = "arn:aws:iam::111122223333:oidc-provider/kc.example.com/auth/realms/mciam"
	rdRole = "arn:aws:iam::111122223333:role/mciam-dev"
)

func uintP(v uint) *uint { return &v }

type rdFixture struct {
	svc      *CspAccountReadinessService
	tokens   *fakeRdTokens
	conn     *fakeRdConnTester
	assumer  *fakeRdAssumer
	roles    *fakeRdRoleRepo
	configs  *fakeRdIdpRepo
	mappings *fakeRdMappingRepo
	account  *model.CspAccount
}

// 정상 AWS OIDC 구성: 계정 1, IdP Config 10(role_arn), CspRole 100(매핑 1건)
func newRdFixture() *rdFixture {
	account := &model.CspAccount{ID: 1, Name: "aws-dev", CspType: "aws", IsActive: true,
		AccountInfo: map[string]string{"account_id": "111122223333", "region": "ap-northeast-2"}}
	cfg := &model.CspIdpConfig{ID: 10, Name: "aws-oidc", CspAccountID: 1, AuthMethod: model.AuthMethodOIDC, IsActive: true,
		Config: map[string]string{"role_arn": "arn:aws:iam::111122223333:role/mciam-admin"}}
	role := &model.CspRole{ID: 100, Name: "mciam-dev", CspType: "aws", Status: "created",
		IdpIdentifier: rdIdp, IamIdentifier: rdRole,
		CspAccountID: uintP(1), CspIdpConfigID: uintP(10), CspIdpConfig: cfg}

	f := &rdFixture{
		tokens:   &fakeRdTokens{},
		conn:     &fakeRdConnTester{errs: map[uint]error{}},
		assumer:  &fakeRdAssumer{errs: map[string]error{}},
		roles:    &fakeRdRoleRepo{roles: []*model.CspRole{role}},
		configs:  &fakeRdIdpRepo{configs: []*model.CspIdpConfig{cfg}},
		mappings: &fakeRdMappingRepo{counts: map[uint]int{100: 1}},
		account:  account,
	}
	f.svc = &CspAccountReadinessService{
		accountRepo:   &fakeRdAccountRepo{account: account},
		idpConfigRepo: f.configs,
		roleRepo:      f.roles,
		mappingRepo:   f.mappings,
		tokens:        f.tokens,
		connTester:    f.conn,
		awsAssumer:    f.assumer,
		now:           func() time.Time { return time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC) },
	}
	return f
}

func stageStatus(t *testing.T, resp *model.CspAccountReadinessResponse) map[int]model.ReadinessStatus {
	t.Helper()
	require.Len(t, resp.Stages, 7)
	out := map[int]model.ReadinessStatus{}
	for i, st := range resp.Stages {
		require.Equal(t, i+1, st.ID, "단계 순서")
		out[st.ID] = st.Status
	}
	return out
}

var adminIssue = ReadinessOptions{LiveChecks: true, CheckIssue: true}

// ── tests ────────────────────────────────────────────────────────────────────

func TestReadiness_AccountNotFound(t *testing.T) {
	f := newRdFixture()
	_, err := f.svc.GetReadiness(context.Background(), 999, adminIssue)
	assert.ErrorIs(t, err, ErrCspAccountNotFound)
}

func TestReadiness_AllOK_AdminCheckIssue(t *testing.T) {
	f := newRdFixture()
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)

	st := stageStatus(t, resp)
	for id := 1; id <= 7; id++ {
		assert.Equal(t, model.ReadinessOK, st[id], "stage %d: %s", id, resp.Stages[id-1].Detail)
	}
	assert.True(t, resp.CanMapRoles)
	require.NotNil(t, resp.CanIssue)
	assert.True(t, *resp.CanIssue)
	assert.True(t, resp.LiveChecks)
	assert.Equal(t, "2026-11-25T00:00:00Z", resp.CheckedAt)

	require.Len(t, resp.CspRoles, 1)
	rr := resp.CspRoles[0]
	assert.Equal(t, model.ReadinessLinkageAccount, rr.Linkage)
	assert.Equal(t, "OIDC", rr.AuthMethod)
	assert.Equal(t, 1, rr.MappingCount)
	assert.Equal(t, model.ReadinessOK, rr.IssueStatus)
	assert.NotContains(t, rr.IssueDetail, "AKIA", "자격증명은 응답에 담지 않음")

	assert.Equal(t, []uint{10}, f.conn.calls)
	assert.Equal(t, []string{rdRole}, f.assumer.calls)
	assert.Equal(t, 1, f.tokens.impCalls)
}

func TestReadiness_NoCheckIssue_DoesNotAssume(t *testing.T) {
	f := newRdFixture()
	resp, err := f.svc.GetReadiness(context.Background(), 1, ReadinessOptions{LiveChecks: true})
	require.NoError(t, err)

	st := stageStatus(t, resp)
	assert.Equal(t, model.ReadinessOK, st[4], "Admin 이면 ④ 는 항상 수행")
	assert.Equal(t, model.ReadinessPending, st[7])
	assert.Nil(t, resp.CanIssue)
	assert.True(t, resp.CanMapRoles)
	assert.Empty(t, f.assumer.calls)
	assert.Equal(t, 0, f.tokens.impCalls)
	assert.Equal(t, model.ReadinessPending, resp.CspRoles[0].IssueStatus)
}

func TestReadiness_NonAdmin_SkipsLiveCalls(t *testing.T) {
	f := newRdFixture()
	resp, err := f.svc.GetReadiness(context.Background(), 1, ReadinessOptions{LiveChecks: false, CheckIssue: true})
	require.NoError(t, err)

	st := stageStatus(t, resp)
	assert.Equal(t, model.ReadinessOK, st[1], "Keycloak 토큰 확인은 권한과 무관")
	assert.Equal(t, model.ReadinessSkipped, st[4])
	assert.Equal(t, model.ReadinessSkipped, st[7])
	assert.Nil(t, resp.CanIssue)
	assert.False(t, resp.LiveChecks)
	assert.Empty(t, f.conn.calls)
	assert.Empty(t, f.assumer.calls)
	assert.Equal(t, model.ReadinessSkipped, resp.CspRoles[0].IssueStatus)
}

func TestReadiness_KeycloakClientMissing(t *testing.T) {
	f := newRdFixture()
	f.tokens.ccErr = errors.New("401 Unauthorized: invalid_client")
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)

	st := stageStatus(t, resp)
	assert.Equal(t, model.ReadinessFailed, st[1])
	assert.Contains(t, resp.Stages[0].Detail, "invalid_client")
	assert.NotEmpty(t, resp.Stages[0].NextAction)
	assert.Equal(t, model.ReadinessFailed, st[4], "OIDC 연결 테스트는 토큰 없이 불가")
	assert.Empty(t, f.conn.calls)
	assert.Empty(t, f.assumer.calls)
	assert.Equal(t, model.ReadinessSkipped, resp.CspRoles[0].IssueStatus)
	require.NotNil(t, resp.CanIssue)
	assert.False(t, *resp.CanIssue)
}

func TestReadiness_InactiveAccountAndMissingAccountInfo(t *testing.T) {
	f := newRdFixture()
	f.account.IsActive = false
	resp, err := f.svc.GetReadiness(context.Background(), 1, ReadinessOptions{})
	require.NoError(t, err)
	assert.Equal(t, model.ReadinessFailed, stageStatus(t, resp)[2])

	f.account.IsActive = true
	f.account.AccountInfo = map[string]string{}
	resp, err = f.svc.GetReadiness(context.Background(), 1, ReadinessOptions{})
	require.NoError(t, err)
	assert.Equal(t, model.ReadinessFailed, stageStatus(t, resp)[2])
	assert.Contains(t, resp.Stages[1].Detail, "account_id")
}

func TestReadiness_IdpConfig(t *testing.T) {
	t.Run("활성 설정 없음 → pending, ④ skipped", func(t *testing.T) {
		f := newRdFixture()
		f.configs.configs[0].IsActive = false
		resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
		require.NoError(t, err)
		st := stageStatus(t, resp)
		assert.Equal(t, model.ReadinessPending, st[3])
		assert.Equal(t, model.ReadinessSkipped, st[4])
		assert.Empty(t, f.conn.calls)
	})
	t.Run("role_arn 누락 → failed", func(t *testing.T) {
		f := newRdFixture()
		f.configs.configs[0].Config = map[string]string{}
		resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
		require.NoError(t, err)
		st := stageStatus(t, resp)
		assert.Equal(t, model.ReadinessFailed, st[3])
		assert.Contains(t, resp.Stages[2].Detail, "role_arn")
		assert.Equal(t, model.ReadinessSkipped, st[4])
	})
	t.Run("연결 테스트 실패 → ④ failed", func(t *testing.T) {
		f := newRdFixture()
		f.conn.errs[10] = errors.New("AccessDenied")
		resp, err := f.svc.GetReadiness(context.Background(), 1, ReadinessOptions{LiveChecks: true})
		require.NoError(t, err)
		assert.Equal(t, model.ReadinessFailed, stageStatus(t, resp)[4])
		assert.Contains(t, resp.Stages[3].Detail, "AccessDenied")
	})
}

func TestReadiness_CspRoleProblems(t *testing.T) {
	f := newRdFixture()
	otherCfg := &model.CspIdpConfig{ID: 20, Name: "other", CspAccountID: 2, AuthMethod: model.AuthMethodOIDC, IsActive: true}
	f.roles.roles = append(f.roles.roles,
		// notyet 이 들어간 신뢰 정책 (IAM-BUG-041 증상), 계정 미기록
		&model.CspRole{ID: 101, Name: "mciam-notyet", CspType: "aws", Status: "created",
			IdpIdentifier: "arn:aws:iam::notyet:oidc-provider/x/realms/mciam", IamIdentifier: "arn:aws:iam::111122223333:role/mciam-notyet"},
		// 생성 실패
		&model.CspRole{ID: 102, Name: "mciam-failed", CspType: "aws", Status: "failed", IdpIdentifier: rdIdp},
		// 다른 계정의 IdP Config 에 연결
		&model.CspRole{ID: 103, Name: "mciam-other", CspType: "aws", Status: "created", IdpIdentifier: rdIdp,
			IamIdentifier: "arn:aws:iam::111122223333:role/mciam-other", CspIdpConfigID: uintP(20), CspIdpConfig: otherCfg},
		// SAML 인데 saml_client_id 없음
		&model.CspRole{ID: 104, Name: "mciam-saml", CspType: "aws", Status: "created", IdpIdentifier: rdIdp,
			IamIdentifier: "arn:aws:iam::111122223333:role/mciam-saml", CspIdpConfigID: uintP(30),
			CspIdpConfig: &model.CspIdpConfig{ID: 30, CspAccountID: 1, AuthMethod: model.AuthMethodSAML, IsActive: true}},
	)
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)

	byID := map[uint]model.CspRoleReadiness{}
	for _, rr := range resp.CspRoles {
		byID[rr.CspRoleID] = rr
	}
	assert.Equal(t, model.ReadinessOK, byID[100].Status)

	assert.Equal(t, model.ReadinessFailed, byID[101].Status)
	assert.Contains(t, byID[101].Detail, "notyet")
	assert.Equal(t, model.ReadinessLinkageCspType, byID[101].Linkage)

	assert.Equal(t, model.ReadinessFailed, byID[102].Status)
	assert.Contains(t, byID[102].Detail, "status")
	assert.Contains(t, byID[102].Detail, "IAM Identifier")

	assert.Equal(t, model.ReadinessFailed, byID[103].Status)
	assert.Contains(t, byID[103].Detail, "다른 계정")

	assert.Equal(t, model.ReadinessFailed, byID[104].Status)
	assert.Contains(t, byID[104].Detail, "saml_client_id")

	for _, id := range []uint{101, 102, 103, 104} {
		assert.Equal(t, model.ReadinessSkipped, byID[id].MappingStatus)
		assert.Equal(t, model.ReadinessSkipped, byID[id].IssueStatus)
	}
	// 설정 미완료 역할은 assume 하지 않음
	assert.Equal(t, []string{rdRole}, f.assumer.calls)
	assert.Equal(t, model.ReadinessOK, stageStatus(t, resp)[5])
	assert.Contains(t, resp.Stages[4].Detail, "1 / 5")
}

func TestReadiness_NoRoles(t *testing.T) {
	f := newRdFixture()
	f.roles.roles = nil
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	st := stageStatus(t, resp)
	assert.Equal(t, model.ReadinessPending, st[5])
	assert.Equal(t, model.ReadinessSkipped, st[6])
	assert.Equal(t, model.ReadinessSkipped, st[7])
	assert.False(t, resp.CanMapRoles)
	assert.Nil(t, resp.CanIssue)
	assert.NotNil(t, resp.CspRoles, "빈 배열로 직렬화")
}

func TestReadiness_AssumeOKButNotMapped(t *testing.T) {
	f := newRdFixture()
	f.mappings.counts = nil
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	st := stageStatus(t, resp)
	assert.Equal(t, model.ReadinessPending, st[6])
	assert.Equal(t, model.ReadinessPending, st[7])
	assert.True(t, resp.CanMapRoles)
	require.NotNil(t, resp.CanIssue)
	assert.False(t, *resp.CanIssue, "매핑 없이는 실제 발급 불가")
	assert.Equal(t, model.ReadinessOK, resp.CspRoles[0].IssueStatus)
}

func TestReadiness_AssumeFails(t *testing.T) {
	f := newRdFixture()
	f.assumer.errs[rdRole] = errors.New("InvalidIdentityToken: audience mismatch")
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	assert.Equal(t, model.ReadinessFailed, stageStatus(t, resp)[7])
	assert.Equal(t, model.ReadinessFailed, resp.CspRoles[0].IssueStatus)
	assert.Contains(t, resp.CspRoles[0].IssueDetail, "audience")
	require.NotNil(t, resp.CanIssue)
	assert.False(t, *resp.CanIssue)
}

func TestReadiness_NonAwsCsp_NotApplicable(t *testing.T) {
	f := newRdFixture()
	f.account.CspType = "gcp"
	f.account.AccountInfo = map[string]string{"project_id": "p1"}
	cfg := &model.CspIdpConfig{ID: 10, Name: "gcp-oidc", CspAccountID: 1, AuthMethod: model.AuthMethodOIDC, IsActive: true}
	f.configs.configs = []*model.CspIdpConfig{cfg}
	f.roles.roles = []*model.CspRole{{ID: 100, Name: "mciam-gcp", CspType: "gcp", Status: "created",
		IdpIdentifier: "projects/1/locations/global/workloadIdentityPools/p/providers/kc", IamIdentifier: "sa@p1.iam.gserviceaccount.com",
		CspAccountID: uintP(1), CspIdpConfigID: uintP(10), CspIdpConfig: cfg}}

	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	st := stageStatus(t, resp)
	assert.Equal(t, model.ReadinessOK, st[3], "GCP OIDC 는 필수 config 키 없음")
	assert.Equal(t, model.ReadinessNotApplicable, st[4])
	assert.Equal(t, model.ReadinessOK, st[5])
	assert.Equal(t, model.ReadinessNotApplicable, st[7])
	assert.Equal(t, model.ReadinessNotApplicable, resp.CspRoles[0].IssueStatus)
	assert.Nil(t, resp.CanIssue)
	assert.Empty(t, f.conn.calls)
	assert.Empty(t, f.assumer.calls)
}

func TestReadiness_AlibabaRequiresConfigLink(t *testing.T) {
	f := newRdFixture()
	f.account.CspType = "alibaba"
	f.configs.configs = []*model.CspIdpConfig{{ID: 10, Name: "ali", CspAccountID: 1, AuthMethod: model.AuthMethodOIDC, IsActive: true,
		Config: map[string]string{}}}
	f.roles.roles = []*model.CspRole{{ID: 100, Name: "mciam-ali", CspType: "alibaba", Status: "created",
		IdpIdentifier: "acs:ram::1:oidc-provider/kc", IamIdentifier: "acs:ram::1:role/mciam-ali"}}

	resp, err := f.svc.GetReadiness(context.Background(), 1, ReadinessOptions{})
	require.NoError(t, err)
	st := stageStatus(t, resp)
	assert.Equal(t, model.ReadinessFailed, st[3])
	assert.Contains(t, resp.Stages[2].Detail, "audience")
	assert.Equal(t, model.ReadinessFailed, resp.CspRoles[0].Status)
	assert.Contains(t, resp.CspRoles[0].Detail, "cspIdpConfigId")
}

func TestIdpConfigRequiredKeys(t *testing.T) {
	assert.Equal(t, []string{"role_arn"}, idpConfigRequiredKeys("aws", model.AuthMethodOIDC))
	assert.Equal(t, []string{"tenant_id", "client_id"}, idpConfigRequiredKeys("azure", model.AuthMethodOIDC))
	assert.Empty(t, idpConfigRequiredKeys("tencent", model.AuthMethodOIDC), "Tencent STS 는 SKIP 이라 장기 키가 필요 없다")
	assert.Equal(t, []string{"access_key_id", "secret_access_key"}, idpConfigRequiredKeys("ncp", model.AuthMethodSecretKey))
	assert.Nil(t, idpConfigRequiredKeys("aws", model.AuthMethodSAML))
	assert.Nil(t, idpConfigRequiredKeys("gcp", model.AuthMethodOIDC))
}

func TestReadiness_AssumeRegion(t *testing.T) {
	f := newRdFixture()
	_, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	assert.Equal(t, []string{"ap-northeast-2"}, f.assumer.regions)

	// 계정에 region 이 없으면 기본 리전(서울) (IAM-BUG-065)
	f = newRdFixture()
	f.account.AccountInfo = map[string]string{"account_id": "111122223333"}
	_, err = f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	assert.Equal(t, []string{"ap-northeast-2"}, f.assumer.regions)

	f = newRdFixture()
	f.account.AccountInfo["region"] = "us-east-1"
	_, err = f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	assert.Equal(t, []string{"us-east-1"}, f.assumer.regions)
}

// ── ⑦ 참고: 신뢰 정책 판정 (IAM-TECH-045 M2) ─────────────────────────────────

type fakeRdTrust struct {
	checks  map[uint]*model.TrustPolicyCheck // cspRoleID -> 판정
	calls   []uint
	methods []string
}

func (f *fakeRdTrust) VerifyTargetTrustPolicy(ctx context.Context, role *model.CspRole, methods ...string) *model.TrustPolicyCheck {
	f.calls = append(f.calls, role.ID)
	f.methods = append(f.methods, methods...)
	if c, ok := f.checks[role.ID]; ok {
		return c
	}
	return &model.TrustPolicyCheck{Status: model.TrustPolicyOK}
}

func withTrust(f *rdFixture) *fakeRdTrust {
	tr := &fakeRdTrust{checks: map[uint]*model.TrustPolicyCheck{}}
	f.svc.trust = tr
	return tr
}

func TestReadiness_Trust_OK(t *testing.T) {
	f := newRdFixture()
	tr := withTrust(f)
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	require.NotNil(t, resp.CspRoles[0].TrustPolicy)
	assert.Equal(t, model.TrustPolicyOK, resp.CspRoles[0].TrustPolicy.Status)
	assert.Empty(t, resp.CspRoles[0].TrustPolicy.NextAction)
	assert.Equal(t, []string{"OIDC"}, tr.methods, "역할의 인증 방식만 본다")
	assert.Equal(t, model.ReadinessOK, stageStatus(t, resp)[7])
}

// assume 실패 + 신뢰 정책 mismatch: 원인을 trustPolicy 로 구분하고 재동기화 API 를 안내한다
func TestReadiness_Trust_MismatchExplainsAssumeFailure(t *testing.T) {
	f := newRdFixture()
	f.assumer.errs[rdRole] = errors.New("AccessDenied: Not authorized to perform sts:AssumeRoleWithWebIdentity")
	tr := withTrust(f)
	tr.checks[100] = &model.TrustPolicyCheck{Status: model.TrustPolicyMismatch, Statements: []model.TrustStatementCheck{
		{AuthMethod: "OIDC", Status: model.TrustPolicyMismatch, Message: "aud condition kc.example.com/auth/realms/mciam:aud is missing"}}}
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)

	rr := resp.CspRoles[0]
	assert.Equal(t, model.ReadinessFailed, rr.IssueStatus, "⑦ 은 실제 assume 결과 그대로")
	require.NotNil(t, rr.TrustPolicy)
	assert.Equal(t, model.TrustPolicyMismatch, rr.TrustPolicy.Status)
	assert.Contains(t, rr.TrustPolicy.Detail, "aud condition")
	assert.Contains(t, rr.TrustPolicy.NextAction, "/api/csp-target-roles/id/100/trust-policy/sync")
	st7 := resp.Stages[6]
	assert.Equal(t, model.ReadinessFailed, st7.Status)
	assert.Contains(t, st7.NextAction, "trust-policy/sync")
}

// 조회 실패는 trustPolicy.status=error 로만 표시하고 ⑦ 판정은 바꾸지 않는다
func TestReadiness_Trust_ErrorDoesNotChangeStage(t *testing.T) {
	f := newRdFixture()
	tr := withTrust(f)
	tr.checks[100] = &model.TrustPolicyCheck{Status: model.TrustPolicyError, Message: "the management role is not allowed to call iam:GetRole"}
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	assert.Equal(t, model.ReadinessOK, stageStatus(t, resp)[7])
	assert.Equal(t, model.ReadinessOK, resp.CspRoles[0].IssueStatus)
	require.NotNil(t, resp.CspRoles[0].TrustPolicy)
	assert.Equal(t, model.TrustPolicyError, resp.CspRoles[0].TrustPolicy.Status)
	assert.Contains(t, resp.CspRoles[0].TrustPolicy.Detail, "iam:GetRole")
	assert.Empty(t, resp.Stages[6].NextAction)
}

// SAML Role 은 ⑦ 실제 발급 검사를 지원하지 않지만 신뢰 정책 판정은 보여 준다
func TestReadiness_Trust_SamlRoleShown(t *testing.T) {
	f := newRdFixture()
	saml := &model.CspIdpConfig{ID: 11, Name: "aws-saml", CspAccountID: 1, AuthMethod: model.AuthMethodSAML, IsActive: true,
		Config: map[string]string{"saml_provider_arn": "arn:aws:iam::111122223333:saml-provider/kc"}}
	f.configs.configs = append(f.configs.configs, saml)
	f.roles.roles = append(f.roles.roles, &model.CspRole{ID: 101, Name: "mciam-saml", CspType: "aws", Status: "created",
		IdpIdentifier: "arn:aws:iam::111122223333:saml-provider/kc", IamIdentifier: "arn:aws:iam::111122223333:role/mciam-saml",
		CspAccountID: uintP(1), CspIdpConfigID: uintP(11), CspIdpConfig: saml,
		ExtendedConfig: map[string]interface{}{"saml_client_id": "urn:amazon:webservices"}})
	tr := withTrust(f)
	tr.checks[101] = &model.TrustPolicyCheck{Status: model.TrustPolicyMissing, Message: "no statement trusts the SAML provider"}
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	require.Len(t, resp.CspRoles, 2)
	sr := resp.CspRoles[1]
	assert.Equal(t, model.ReadinessNotApplicable, sr.IssueStatus)
	require.NotNil(t, sr.TrustPolicy)
	assert.Equal(t, model.TrustPolicyMissing, sr.TrustPolicy.Status)
	assert.Contains(t, sr.TrustPolicy.Detail, "SAML provider")
	assert.Contains(t, sr.TrustPolicy.NextAction, "/api/csp-target-roles/id/101/")
	assert.Equal(t, []string{"OIDC", "SAML"}, tr.methods)
	assert.Equal(t, model.ReadinessOK, stageStatus(t, resp)[7], "OIDC Role assume 성공이면 ⑦ ok, SAML 판정은 참고")
}

// checkIssue 없이, 또는 PlatformAdmin 이 아니면 AWS 조회를 하지 않는다
func TestReadiness_Trust_OnlyWithLiveCheckIssue(t *testing.T) {
	for _, opts := range []ReadinessOptions{{LiveChecks: true}, {LiveChecks: false, CheckIssue: true}} {
		f := newRdFixture()
		tr := withTrust(f)
		resp, err := f.svc.GetReadiness(context.Background(), 1, opts)
		require.NoError(t, err)
		assert.Empty(t, tr.calls, "%+v", opts)
		assert.Nil(t, resp.CspRoles[0].TrustPolicy)
	}
}

// 설정 미완료(⑤ failed) Role 과 비 AWS 는 판정하지 않는다
func TestReadiness_Trust_SkipsNotReadyAndNonAws(t *testing.T) {
	f := newRdFixture()
	f.roles.roles[0].IamIdentifier = ""
	tr := withTrust(f)
	_, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	assert.Empty(t, tr.calls)

	g := newRdFixture()
	g.account.CspType = "gcp"
	g.account.AccountInfo = map[string]string{"project_id": "p1"}
	g.roles.roles[0].CspType = "gcp"
	tr2 := withTrust(g)
	_, err = g.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	assert.Empty(t, tr2.calls)
}

// 관리용 값이 빠진 SAML 은 키 이름만 알려주고 판정 상태는 바꾸지 않는다. 조회로 SAML 연결 테스트를 하지 않는다
func TestReadiness_SamlManagementKeysAndConnectionTest(t *testing.T) {
	saml := func(id uint, active bool, values map[string]string) *model.CspIdpConfig {
		return &model.CspIdpConfig{ID: id, Name: fmt.Sprintf("saml-%d", id), CspAccountID: 1, AuthMethod: model.AuthMethodSAML, IsActive: active, Config: values}
	}
	full := samlConfigValues(configKeyManagementSamlClient, "SECRET-VALUE")
	base := newRdFixture()
	before, err := base.svc.GetReadiness(context.Background(), base.account.ID, ReadinessOptions{LiveChecks: true})
	require.NoError(t, err)

	f := newRdFixture()
	f.configs.configs = append(f.configs.configs, saml(901, true, full), saml(902, true, samlConfigValues()), saml(903, true, nil), saml(904, false, nil))
	resp, err := f.svc.GetReadiness(context.Background(), f.account.ID, ReadinessOptions{LiveChecks: true})
	require.NoError(t, err)
	assert.Equal(t, stageStatus(t, before), stageStatus(t, resp), "판정 상태는 그대로")
	detail := resp.Stages[2].Detail
	assert.Contains(t, detail, "saml-902(id=902): "+configKeyManagementSamlClient)
	assert.Contains(t, detail, "saml-903(id=903): role_arn,saml_provider_arn,"+configKeyManagementSamlClient)
	assert.NotContains(t, detail[strings.Index(detail, "관리용 값이 빠진"):], "saml-901")
	assert.NotContains(t, detail[strings.Index(detail, "관리용 값이 빠진"):], "saml-904")
	body, err := json.Marshal(resp)
	require.NoError(t, err)
	assert.NotContains(t, string(body), "SECRET-VALUE")
	assert.Equal(t, append(base.conn.calls, 901), f.conn.calls, "관리용 값이 모두 있는 활성 SAML 만 연결 테스트한다")
	assert.Contains(t, resp.Stages[3].Detail, "saml-901(id=901)")
	assert.Contains(t, resp.Stages[3].Detail, "saml-902(id=902): "+configKeyManagementSamlClient)
	assert.NotContains(t, resp.Stages[3].Detail, "saml-904")
}

// ④ SAML 연결 테스트 (IAM-TECH-058): PlatformAdmin 조회에서만, 관리용 값이 모두 있는 활성 aws SAML Config 만
func TestReadiness_SamlConnectionTest(t *testing.T) {
	saml := func(id uint, values map[string]string) *model.CspIdpConfig {
		return &model.CspIdpConfig{ID: id, Name: fmt.Sprintf("saml-%d", id), CspAccountID: 1, AuthMethod: model.AuthMethodSAML, IsActive: true, Config: values}
	}
	full := samlConfigValues(configKeyManagementSamlClient, "mgmt-saml")
	samlOnly := func(cfgs ...*model.CspIdpConfig) *rdFixture {
		f := newRdFixture()
		f.configs.configs = cfgs
		for _, role := range f.roles.roles {
			role.CspIdpConfigID, role.CspIdpConfig = nil, nil
		}
		return f
	}
	stage4 := func(t *testing.T, f *rdFixture, opts ReadinessOptions) model.ReadinessStage {
		t.Helper()
		resp, err := f.svc.GetReadiness(context.Background(), f.account.ID, opts)
		require.NoError(t, err)
		require.Len(t, resp.Stages, 7)
		return resp.Stages[3]
	}

	t.Run("SAML 만: 성공", func(t *testing.T) {
		f := samlOnly(saml(901, full))
		st := stage4(t, f, ReadinessOptions{LiveChecks: true})
		assert.Equal(t, model.ReadinessOK, st.Status, st.Detail)
		assert.Equal(t, []uint{901}, f.conn.calls)
		require.Len(t, f.conn.limits, 1)
		assert.True(t, f.conn.limits[0] > 0 && f.conn.limits[0] <= readinessLiveCallTimeout, "OIDC 와 같은 시간 제한: %v", f.conn.limits[0])
	})
	t.Run("SAML 만: 실패하면 실패, SAML 안내", func(t *testing.T) {
		f := samlOnly(saml(901, full))
		f.conn.errs[901] = errors.New("AWS SAML connection test failed: AccessDenied")
		st := stage4(t, f, ReadinessOptions{LiveChecks: true})
		assert.Equal(t, model.ReadinessFailed, st.Status)
		assert.Contains(t, st.Detail, "AccessDenied")
		assert.Contains(t, st.NextAction, "SAML")
		assert.Equal(t, []uint{901}, f.conn.calls, "OIDC 로 바꿔 테스트하지 않는다")
	})
	t.Run("SAML 실패와 OIDC 성공은 따로 보인다", func(t *testing.T) {
		f := newRdFixture()
		f.configs.configs = append(f.configs.configs, saml(901, full))
		f.conn.errs[901] = errors.New("saml failed")
		st := stage4(t, f, ReadinessOptions{LiveChecks: true})
		assert.Equal(t, model.ReadinessOK, st.Status)
		assert.Contains(t, st.Detail, "연결 성공: aws-oidc(id=10)")
		assert.Contains(t, st.Detail, "실패: saml-901(id=901): saml failed")
		assert.Equal(t, []uint{10, 901}, f.conn.calls)
	})
	t.Run("Keycloak OIDC 토큰이 없어도 SAML 은 테스트한다", func(t *testing.T) {
		f := newRdFixture()
		f.tokens.ccErr = errors.New("no oidc client")
		f.configs.configs = append(f.configs.configs, saml(901, full))
		st := stage4(t, f, ReadinessOptions{LiveChecks: true})
		assert.Equal(t, []uint{901}, f.conn.calls)
		assert.Contains(t, st.Detail, "aws-oidc(id=10): Keycloak OIDC 토큰 없음")
	})
	t.Run("관리용 값이 빠지면 호출하지 않고 키만 안내", func(t *testing.T) {
		f := samlOnly(saml(902, samlConfigValues()), saml(903, map[string]string{"role_arn": "SECRET-ROLE"}))
		st := stage4(t, f, ReadinessOptions{LiveChecks: true})
		assert.Empty(t, f.conn.calls)
		assert.Equal(t, model.ReadinessNotApplicable, st.Status)
		assert.NotContains(t, st.Detail, "미지원")
		assert.Contains(t, st.Detail, "saml-902(id=902): "+configKeyManagementSamlClient)
		assert.Contains(t, st.Detail, "saml-903(id=903): saml_provider_arn,"+configKeyManagementSamlClient)
		assert.NotContains(t, st.Detail+st.NextAction, "SECRET-ROLE")
		assert.Contains(t, st.NextAction, "/api/setup/keycloak-saml")
	})
	t.Run("일반 사용자 조회는 호출하지 않는다", func(t *testing.T) {
		f := samlOnly(saml(901, full), saml(902, samlConfigValues()))
		st := stage4(t, f, ReadinessOptions{LiveChecks: false, CheckIssue: true})
		assert.Equal(t, model.ReadinessSkipped, st.Status)
		assert.Empty(t, f.conn.calls)
		assert.Contains(t, st.Detail, "saml-902(id=902)")
	})
	t.Run("aws 가 아니면 그대로 미지원", func(t *testing.T) {
		f := samlOnly(saml(901, full))
		f.account.CspType = "alibaba"
		st := stage4(t, f, ReadinessOptions{LiveChecks: true})
		assert.Empty(t, f.conn.calls)
		assert.Contains(t, st.Detail, "미지원")
	})
}

// 매핑과 소속 Config 의 인증 방식이 다르면 알려주기만 한다
func TestReadiness_MappingMismatchIsShown(t *testing.T) {
	f := newRdFixture()
	require.NotEmpty(t, f.roles.roles)
	role := f.roles.roles[0]
	before, err := f.svc.GetReadiness(context.Background(), f.account.ID, ReadinessOptions{})
	require.NoError(t, err)
	for _, r := range before.CspRoles {
		assert.Empty(t, r.MappingWarning)
	}
	body, _ := json.Marshal(before)
	assert.NotContains(t, string(body), "mappingWarning", "다르지 않으면 응답 형식이 그대로다")

	f.mappings.methods = map[uint][]string{role.ID: {"OIDC", "SAML"}}
	resp, err := f.svc.GetReadiness(context.Background(), f.account.ID, ReadinessOptions{})
	require.NoError(t, err)
	assert.Equal(t, stageStatus(t, before), stageStatus(t, resp))
	for _, r := range resp.CspRoles {
		if r.CspRoleID == role.ID {
			assert.Contains(t, r.MappingWarning, "(SAML)")
		} else {
			assert.Empty(t, r.MappingWarning)
		}
	}
	assert.Contains(t, resp.Stages[5].Detail, "1건")
}

// ⑦ AWS SAML Role 은 실제 assume 없이 발급 설정을 DB 값으로만 확인한다 (IAM-TECH-058 3단계)
func TestReadiness_SamlIssueSettings(t *testing.T) {
	samlRole := func(f *rdFixture, ext string, cfgValues map[string]string) *model.CspRole {
		cfg := &model.CspIdpConfig{ID: 20, Name: "aws-saml", CspAccountID: 1, AuthMethod: model.AuthMethodSAML, IsActive: true, Config: cfgValues}
		role := &model.CspRole{ID: 200, Name: "mciam-saml", CspType: "aws", Status: "created", IdpIdentifier: pairProvider,
			IamIdentifier: "arn:aws:iam::111122223333:role/mciam-saml", CspAccountID: uintP(1), CspIdpConfigID: uintP(20), CspIdpConfig: cfg}
		if ext != "" {
			role.ExtendedConfig = map[string]interface{}{configKeyUserSamlClient: ext}
		}
		f.configs.configs = append(f.configs.configs, cfg)
		f.roles.roles = append(f.roles.roles, role)
		f.mappings.counts[200] = 1
		return role
	}
	issue := func(t *testing.T, f *rdFixture) (model.ReadinessStage, model.CspRoleReadiness) {
		t.Helper()
		resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
		require.NoError(t, err)
		for _, rr := range resp.CspRoles {
			if rr.CspRoleID == 200 {
				return resp.Stages[6], rr
			}
		}
		t.Fatal("SAML role not in response")
		return model.ReadinessStage{}, model.CspRoleReadiness{}
	}
	newCfg := map[string]string{"saml_provider_arn": pairProvider, configKeyUserSamlClient: "user-saml"}

	t.Run("서비스 계정 방식, 쌍 applied", func(t *testing.T) {
		f := newRdFixture()
		samlRole(f, "", newCfg)
		var looked []string
		f.svc.issuePairs = func(role *model.CspRole, client string) (*model.CspSamlRolePair, error) {
			looked = append(looked, client)
			return &model.CspSamlRolePair{Status: model.SamlPairApplied}, nil
		}
		stage, rr := issue(t, f)
		assert.Equal(t, model.ReadinessNotApplicable, rr.IssueStatus)
		assert.Contains(t, rr.IssueDetail, "서비스 계정")
		assert.Contains(t, rr.IssueDetail, "saml_client_id=user-saml(소속 IdP Config)")
		assert.Contains(t, rr.IssueDetail, "Role 쌍 applied")
		assert.Equal(t, []string{"user-saml"}, looked)
		assert.Equal(t, model.ReadinessOK, stage.Status, "OIDC Role 판정은 그대로")
		assert.Equal(t, []string{rdRole}, f.assumer.calls, "SAML Role 로 AWS 를 부르지 않는다")
	})
	t.Run("CspRole 값이 다르면 그 클라이언트로 쌍을 보고 알린다", func(t *testing.T) {
		f := newRdFixture()
		samlRole(f, "role-saml", newCfg)
		var looked []string
		f.svc.issuePairs = func(role *model.CspRole, client string) (*model.CspSamlRolePair, error) {
			looked = append(looked, client)
			return &model.CspSamlRolePair{Status: model.SamlPairApplied}, nil
		}
		_, rr := issue(t, f)
		assert.Equal(t, []string{"role-saml"}, looked)
		assert.Contains(t, rr.IssueDetail, "saml_client_id=role-saml(CspRole extendedConfig)")
		assert.Contains(t, rr.IssueDetail, "설정 API 가 구성·판정하지 않음")
	})
	t.Run("쌍이 없으면 failed 와 조치", func(t *testing.T) {
		f := newRdFixture()
		f.roles.roles, f.configs.configs, f.mappings.counts = nil, nil, map[uint]int{}
		samlRole(f, "", newCfg)
		f.svc.issuePairs = func(*model.CspRole, string) (*model.CspSamlRolePair, error) { return nil, nil }
		stage, rr := issue(t, f)
		assert.Equal(t, model.ReadinessFailed, rr.IssueStatus)
		assert.Contains(t, rr.IssueDetail, samlPairSyncAdvice)
		assert.Equal(t, model.ReadinessNotApplicable, stage.Status)
		assert.Contains(t, stage.Detail, "AWS SAML 발급 설정이 빠진 CSP Role 1건")
		assert.Contains(t, stage.NextAction, samlPairSyncAdvice)
		assert.Empty(t, f.assumer.calls)
	})
	t.Run("password grant 방식", func(t *testing.T) {
		f := newRdFixture()
		samlRole(f, "urn:amazon:webservices", map[string]string{"saml_provider_arn": pairProvider})
		f.svc.issuePairs = func(*model.CspRole, string) (*model.CspSamlRolePair, error) {
			t.Error("password grant 방식은 쌍을 보지 않는다")
			return nil, nil
		}
		_, rr := issue(t, f)
		assert.Equal(t, model.ReadinessNotApplicable, rr.IssueStatus)
		assert.Contains(t, rr.IssueDetail, "password grant")
	})
	t.Run("saml_client_id 가 없으면 ⑤ 에서 설정 미완료", func(t *testing.T) {
		f := newRdFixture()
		samlRole(f, "", map[string]string{"saml_provider_arn": pairProvider})
		_, rr := issue(t, f)
		assert.Equal(t, model.ReadinessFailed, rr.Status)
		assert.Contains(t, rr.Detail, "saml_client_id 미등록 (CspRole extendedConfig·소속 IdP Config 모두 없음)")
		assert.Equal(t, model.ReadinessSkipped, rr.IssueStatus)
	})
	t.Run("관리용 SAML 클라이언트를 사용자용으로 쓰면 ⑤ 에서 설정 미완료", func(t *testing.T) {
		f := newRdFixture()
		samlRole(f, defaultManagementSamlClient, newCfg)
		_, rr := issue(t, f)
		assert.Equal(t, model.ReadinessFailed, rr.Status)
		assert.Contains(t, rr.Detail, "관리용 SAML 클라이언트")
	})
}

// SECRET_KEY CspRole 은 identifier 가 비어도 ⑤ 에서 문제로 보지 않는다. 같은 계정의 OIDC Role 은 그대로 identifier 를 요구한다
func TestReadiness_SecretKeyRoleWithoutIdentifiers(t *testing.T) {
	f := newRdFixture()
	f.account.CspType = "ncp"
	f.account.AccountInfo = map[string]string{}
	sk := &model.CspIdpConfig{ID: 11, Name: "ncp-sk", CspAccountID: 1, AuthMethod: model.AuthMethodSecretKey, IsActive: true,
		Config: map[string]string{"access_key_id": "AK", "secret_access_key": "SK"}}
	oidc := &model.CspIdpConfig{ID: 12, Name: "ncp-oidc", CspAccountID: 1, AuthMethod: model.AuthMethodOIDC, IsActive: true}
	f.configs.configs = []*model.CspIdpConfig{sk, oidc}
	f.roles.roles = []*model.CspRole{
		{ID: 200, Name: "mciam-ncp-secret", CspType: "ncp", Status: "created", CspAccountID: uintP(1), CspIdpConfigID: uintP(11), CspIdpConfig: sk},
		{ID: 201, Name: "mciam-ncp-oidc", CspType: "ncp", Status: "created", CspAccountID: uintP(1), CspIdpConfigID: uintP(12), CspIdpConfig: oidc},
	}
	resp, err := f.svc.GetReadiness(context.Background(), 1, adminIssue)
	require.NoError(t, err)
	byID := map[uint]model.CspRoleReadiness{}
	for _, rr := range resp.CspRoles {
		byID[rr.CspRoleID] = rr
	}
	assert.Equal(t, model.ReadinessOK, byID[200].Status, "%s", byID[200].Detail)
	assert.NotContains(t, byID[200].Detail, "Identifier")
	assert.Equal(t, model.ReadinessFailed, byID[201].Status)
	assert.Contains(t, byID[201].Detail, "IAM Identifier 비어 있음")
	assert.Contains(t, byID[201].Detail, "IDP Identifier 비어 있음")
}
