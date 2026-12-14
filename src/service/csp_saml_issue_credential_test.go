package service

import (
	"context"
	"errors"
	"testing"

	"github.com/m-cmp/mc-iam-manager/constants"
	"github.com/m-cmp/mc-iam-manager/model"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// IAM-TECH-058 3단계: AWS 사용자 발급의 서비스 계정 방식 전환 (Keycloak·STS 는 mock)

// recordingIssueKC password grant 호출을 센다
type recordingIssueKC struct {
	mockKeycloakForCred
	passwordGrants []string
	checked        []string
}

func (m *recordingIssueKC) GetSamlAssertionByServiceAccount(_ context.Context, audience string) (string, error) {
	m.passwordGrants = append(m.passwordGrants, audience)
	return "PASSWORD-GRANT-ASSERTION", nil
}

func (m *recordingIssueKC) CheckSAMLClientConfig(_ context.Context, clientID string) (string, error) {
	m.checked = append(m.checked, clientID)
	return "", nil
}

type recordingIssuer struct {
	calls [][2]string
	err   error
}

func (r *recordingIssuer) Issue(_ context.Context, exchange, saml string) (string, error) {
	r.calls = append(r.calls, [2]string{exchange, saml})
	if r.err != nil {
		return "", r.err
	}
	return "EXCHANGE-ASSERTION", nil
}

// recordingSts AssumeRoleWithSAML 에 넘어온 assertion 을 기록한다
type recordingSts struct {
	mockAwsCredService
	assertions []string
}

func (m *recordingSts) AssumeRoleWithSAML(_ context.Context, roleArn, principalArn, samlAssertion, region string) (*model.CspCredentialResponse, error) {
	m.assertions = append(m.assertions, samlAssertion)
	return awsSamlCred, nil
}

func issueMapping(ext string, cfg map[string]string) *model.RoleMasterCspRoleMapping {
	mapping := buildMapping(constants.AuthMethodSAML, idpArn, roleArn, model.AuthMethodSAML, cfg)
	role := mapping.CspRoles[0]
	role.ID, role.CspType = 7, "aws"
	if ext != "" {
		role.ExtendedConfig = map[string]interface{}{configKeyUserSamlClient: ext}
	}
	return mapping
}

type issueCase struct {
	kc     *recordingIssueKC
	issuer *recordingIssuer
	sts    *recordingSts
	looked []string
	svc    *CspCredentialService
}

func newIssueCase(mapping *model.RoleMasterCspRoleMapping, row *model.CspSamlRolePair) *issueCase {
	c := &issueCase{kc: &recordingIssueKC{}, issuer: &recordingIssuer{}, sts: &recordingSts{}}
	c.svc = newCredServiceWithMocks(credServiceDeps{aws: &mockAwsCredService{}, kc: c.kc, userRepo: &mockUserRepoForCred{role: stdUserRole()}, mapRepo: &mockCspMappingRepo{mapping: mapping}})
	c.svc.awsCredService = c.sts
	c.svc.samlIssuer = c.issuer
	c.svc.issuePairLookup = func(role *model.CspRole, client string) (*model.CspSamlRolePair, error) {
		c.looked = append(c.looked, client)
		if row == nil {
			return nil, nil
		}
		copied := *row
		copied.SamlClientID, copied.Pair = client, issueSamlPair(role)
		return &copied, nil
	}
	return c
}

func TestAwsSamlIssue_ServiceAccountMode(t *testing.T) {
	applied := &model.CspSamlRolePair{Status: model.SamlPairApplied}
	newCfg := map[string]string{configKeyUserSamlClient: "user-saml"}

	t.Run("새 값이 있으면 사용자용 교환으로 발급하고 password grant 를 쓰지 않는다", func(t *testing.T) {
		c := newIssueCase(issueMapping("", newCfg), applied)
		_, err := c.svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("aws", "SAML"))
		require.NoError(t, err)
		assert.Equal(t, [][2]string{{SamlExchangeClientIssue, "user-saml"}}, c.issuer.calls)
		assert.Empty(t, c.kc.passwordGrants)
		assert.Equal(t, []string{"EXCHANGE-ASSERTION"}, c.sts.assertions)
		assert.Equal(t, []string{"user-saml"}, c.looked)
		assert.Equal(t, []string{"user-saml"}, c.kc.checked)
	})
	t.Run("CspRole 값이 다르면 쌍 확인·교환·Keycloak 확인 모두 그 클라이언트", func(t *testing.T) {
		c := newIssueCase(issueMapping("role-saml", newCfg), applied)
		_, err := c.svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("aws", "SAML"))
		require.NoError(t, err)
		assert.Equal(t, [][2]string{{SamlExchangeClientIssue, "role-saml"}}, c.issuer.calls)
		assert.Equal(t, []string{"role-saml"}, c.looked)
		assert.Equal(t, []string{"role-saml"}, c.kc.checked)
	})
	for name, row := range map[string]*model.CspSamlRolePair{"쌍 기록 없음": nil, "쌍 실패": {Status: model.SamlPairFailed, LastError: "Keycloak role creation failed (HTTP 500)"}} {
		t.Run(name+"이면 400 이고 교환·STS 를 부르지 않는다", func(t *testing.T) {
			c := newIssueCase(issueMapping("", newCfg), row)
			_, err := c.svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("aws", "SAML"))
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrSAMLConfigMissing)
			assert.Contains(t, err.Error(), samlPairSyncAdvice)
			assert.Empty(t, c.issuer.calls)
			assert.Empty(t, c.kc.passwordGrants)
			assert.Empty(t, c.sts.assertions)
		})
	}
	t.Run("교환이 실패해도 password grant 로 바꾸지 않는다", func(t *testing.T) {
		c := newIssueCase(issueMapping("", newCfg), applied)
		c.issuer.err = &kcCallError{Op: "SAML token exchange", Status: 403}
		_, err := c.svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("aws", "SAML"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "HTTP 403")
		assert.Contains(t, err.Error(), "password grant is not used instead")
		assert.Empty(t, c.kc.passwordGrants)
		assert.Empty(t, c.sts.assertions)
	})
	t.Run("Config 에 새 값이 없으면 지금처럼 password grant 이고 쌍을 보지 않는다", func(t *testing.T) {
		c := newIssueCase(issueMapping("urn:amazon:webservices", nil), nil)
		_, err := c.svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("aws", "SAML"))
		require.NoError(t, err)
		assert.Equal(t, []string{"urn:amazon:webservices"}, c.kc.passwordGrants)
		assert.Empty(t, c.issuer.calls)
		assert.Empty(t, c.looked)
		assert.Equal(t, []string{"PASSWORD-GRANT-ASSERTION"}, c.sts.assertions)
	})
	t.Run("쌍 기록을 읽지 못하면 오류(400 아님)", func(t *testing.T) {
		c := newIssueCase(issueMapping("", newCfg), applied)
		c.svc.issuePairLookup = func(*model.CspRole, string) (*model.CspSamlRolePair, error) { return nil, errors.New("db down") }
		_, err := c.svc.GetTemporaryCredentials(context.Background(), 1, "kc", req("aws", "SAML"))
		require.Error(t, err)
		assert.NotErrorIs(t, err, ErrSAMLConfigMissing)
		assert.Empty(t, c.issuer.calls)
	})
}

// 진단(credentials/validate)도 발급과 같은 경로를 쓴다
func TestValidateAWSWithSAML_ServiceAccountMode(t *testing.T) {
	mapping := buildValMapping("SAML", pairProvider, "arn:aws:iam::111111111111:role/test-role")
	role := mapping.CspRoles[0]
	role.ID, role.CspType = 7, "aws"
	role.ExtendedConfig = nil
	role.CspIdpConfig = &model.CspIdpConfig{AuthMethod: model.AuthMethodSAML, Config: map[string]string{configKeyUserSamlClient: "user-saml"}}
	kc := &mockValKcService{samlAssertion: "PASSWORD-GRANT-ASSERTION"}

	t.Run("쌍이 없으면 2단계에서 실패", func(t *testing.T) {
		svc := newValService(stdValUserRole(), nil, mapping, nil, kc, &mockValAwsService{})
		issuer := &recordingIssuer{}
		svc.samlIssuer = issuer
		svc.issuePairLookup = func(*model.CspRole, string) (*model.CspSamlRolePair, error) { return nil, nil }
		resp, err := svc.ValidateCredentials(context.Background(), 1, "kc_user", valReq("aws", "SAML"))
		require.NoError(t, err)
		assert.Equal(t, 2, resp.FailedStep)
		assert.Contains(t, resp.Steps[1].Detail, samlPairSyncAdvice)
		assert.Empty(t, issuer.calls)
	})
	t.Run("쌍이 있으면 4단계에서 사용자용 교환", func(t *testing.T) {
		svc := newValService(stdValUserRole(), nil, mapping, nil, kc, &mockValAwsService{samlResult: awsSamlCred})
		issuer := &recordingIssuer{}
		svc.samlIssuer = issuer
		svc.issuePairLookup = func(*model.CspRole, string) (*model.CspSamlRolePair, error) {
			return &model.CspSamlRolePair{Status: model.SamlPairApplied}, nil
		}
		resp, err := svc.ValidateCredentials(context.Background(), 1, "kc_user", valReq("aws", "SAML"))
		require.NoError(t, err)
		assert.Equal(t, [][2]string{{SamlExchangeClientIssue, "user-saml"}}, issuer.calls)
		assert.Contains(t, resp.Steps[1].Detail, "service account")
		assert.Greater(t, len(resp.Steps), 3)
		assert.NotContains(t, resp.Steps[3].Detail, "EXCHANGE-ASSERTION", "assertion 은 응답에 넣지 않는다")
	})
}
